package engine

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	store "github.com/kalandramo/lantai/internal/workflow/store/gen"
)

// Applier 在单个数据库事务中执行解释器产出的命令序列（C15 F3）。
//
// 它是哑执行者：不读状态、不做分支判断、不改变命令顺序。命令里缺什么信息，
// 就说明解释器该补，而不是引擎去推断。唯一的例外是本文件顶部的三类机械映射：
// 状态拼写（CR-18）、字符串键到 uuid（CR-21）、事件哈希链（CR-20）。
type Applier struct {
	q                      *store.Queries
	readQ                  *store.Queries
	tx                     pgx.Tx
	batch                  *pgx.Batch
	batchDB                *applierBatchDB
	enqueueCapabilityTasks bool
}

// NewApplier 绑定一个事务。每条事件一个 Applier，不复用。
func NewApplier(tx pgx.Tx) *Applier {
	return newApplier(tx, true)
}

// NewProjectionApplier applies the same transactional Run projection as
// NewApplier but leaves capability scheduling to the external workflow backend.
func NewProjectionApplier(tx pgx.Tx) *Applier {
	return newApplier(tx, false)
}

func newApplier(tx pgx.Tx, enqueueCapabilityTasks bool) *Applier {
	batch := &pgx.Batch{}
	batchDB := &applierBatchDB{batch: batch}
	return &Applier{
		q: store.New(batchDB), readQ: store.New(tx), tx: tx,
		batch: batch, batchDB: batchDB, enqueueCapabilityTasks: enqueueCapabilityTasks,
	}
}

// applierBatchDB queues write-only sqlc calls so a transition uses one database
// round trip for its independent writes. Reads and the final optimistic update
// still use the real transaction directly, preserving the existing transaction
// and fencing boundaries.
type applierBatchDB struct {
	batch *pgx.Batch
	count int
}

func (b *applierBatchDB) Exec(_ context.Context, sql string, args ...interface{}) (pgconn.CommandTag, error) {
	b.batch.Queue(sql, args...)
	b.count++
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (b *applierBatchDB) Query(context.Context, string, ...interface{}) (pgx.Rows, error) {
	return nil, errors.New("engine: unexpected query in write batch")
}

func (b *applierBatchDB) QueryRow(context.Context, string, ...interface{}) pgx.Row {
	return applierBatchRow{err: errors.New("engine: unexpected query row in write batch")}
}

type applierBatchRow struct{ err error }

func (r applierBatchRow) Scan(...interface{}) error { return r.err }

func (a *Applier) flush(ctx context.Context) error {
	if a.batchDB == nil || a.batchDB.count == 0 {
		return nil
	}
	results := a.tx.SendBatch(ctx, a.batch)
	for range a.batchDB.count {
		if _, err := results.Exec(); err != nil {
			return errors.Join(err, results.Close())
		}
	}
	if err := results.Close(); err != nil {
		return err
	}
	a.batch = &pgx.Batch{}
	a.batchDB.batch = a.batch
	a.batchDB.count = 0
	a.q = store.New(a.batchDB)
	return nil
}

var (
	// ErrConcurrentUpdate 表示 wf.runs.version 不匹配：另一个 worker 抢先推进了同一个 run。
	// 调用方应回滚事务、重读 run 行、从 wf.run_events 重放，然后重试整条事件。
	ErrConcurrentUpdate = errors.New("engine: run 行版本冲突，需重读后重试")
	// ErrUnknownCommand 表示解释器产出了引擎不认识的命令，属版本不一致，必须中止。
	ErrUnknownCommand = errors.New("engine: 未知命令类型")
	// ErrBadID 表示状态里的 id 不是合法 uuid。
	ErrBadID = errors.New("engine: id 不是合法 uuid")
	// ErrBadAttempt 表示 attempt 超出 wf.*.attempt 列（int4）的可表示范围。
	ErrBadAttempt = errors.New("engine: attempt 超出 int32 范围")
	// ErrBadSchemaVersion 表示事件版本超出数据库 smallint 的范围。
	ErrBadSchemaVersion = errors.New("engine: event schema version 超出 smallint 范围")
)

// queueCapability 是能力调用的任务队列名。
const queueCapability = "capability"
const queueAgent = "agent"

// Apply 把一次状态转换完整落库。
//
// at 是本次事件的 OccurredAt：引擎不读系统时钟，所有写入的时间戳都来自它，
// 这样同一条事件重放两次写出的行逐字节相同（CR-10）。
//
// expectedVersion 是调用方读 run 行时看到的 wf.runs.version。整个函数只有一处
// 乐观锁：最后的快照更新。其余写入都是幂等的（ON CONFLICT DO NOTHING 或
// 带状态谓词的 UPDATE），所以重放同一条事件不会产生第二份副作用。
//
// 调用方负责开启/提交事务，以及在 ErrConcurrentUpdate 时重试。
func (a *Applier) Apply(ctx context.Context, tr interpreter.Transition, expectedVersion int64, at time.Time) error {
	ec, err := transitionContext(ctx, tr)
	if err != nil {
		return err
	}
	tenantID, err := parseUUID(ec.TenantID)
	if err != nil {
		return fmt.Errorf("tenant_id: %w", err)
	}
	runID, err := parseUUID(tr.State.RunID)
	if err != nil {
		return fmt.Errorf("run_id: %w", err)
	}
	// RLS policy context belongs to the caller's transaction. Setting it here makes
	// the tenant identity used by every statement in this Apply explicit and local.
	if err := a.readQ.SetLocalTenant(ctx, ec.TenantID); err != nil {
		return fmt.Errorf("set transaction tenant: %w", err)
	}
	outboxIndex := 0
	for _, cmd := range tr.Commands {
		if _, ok := cmd.(*interpreter.AppendRunEvent); ok {
			if err := a.flush(ctx); err != nil {
				return fmt.Errorf("flush transition writes: %w", err)
			}
		}
		if err := a.applyOne(ctx, tenantID, runID, tr.State, cmd, &outboxIndex, at); err != nil {
			return fmt.Errorf("命令 %s: %w", cmd.Kind(), err)
		}
	}
	if err := a.flush(ctx); err != nil {
		return fmt.Errorf("flush transition writes: %w", err)
	}
	return a.saveSnapshot(ctx, tenantID, runID, tr.State, expectedVersion, at)
}

func (a *Applier) applyOne(
	ctx context.Context,
	tenantID, runID pgtype.UUID,
	st interpreter.State,
	cmd interpreter.Command,
	outboxIndex *int,
	at time.Time,
) error {
	switch c := cmd.(type) {
	case *interpreter.AppendRunEvent:
		return a.appendEvent(ctx, tenantID, runID, c)

	case *interpreter.SetRunStatus:
		return a.q.SetRunState(ctx, store.SetRunStateParams{
			TenantID:  tenantID,
			RunID:     runID,
			State:     dbRunState(c.Status),
			UpdatedAt: ts(c.At),
		})

	case *interpreter.StartNodeExecution:
		attempt, err := attempt32(c.Attempt)
		if err != nil {
			return err
		}
		return a.q.StartNodeExecution(ctx, store.StartNodeExecutionParams{
			TenantID:  tenantID,
			RunID:     runID,
			NodeID:    c.NodeID,
			Attempt:   attempt,
			StartedAt: ts(c.StartedAt),
		})

	case *interpreter.FinishNodeExecution:
		attempt, err := attempt32(c.Attempt)
		if err != nil {
			return err
		}
		p := store.FinishNodeExecutionParams{
			TenantID:   tenantID,
			RunID:      runID,
			NodeID:     c.NodeID,
			Attempt:    attempt,
			State:      dbNodeState(c.Status),
			FinishedAt: ts(c.FinishedAt),
		}
		if c.Error != nil {
			p.ErrorClass = text(string(c.Error.Class))
			p.ErrorMessage = text(c.Error.Message)
		}
		// 节点输出不写 node_executions：该表没有 output 列，输出只存在于
		// wf.runs.context 的 State 快照里（CR-19）。两处存同一份数据必然漂移。
		return a.q.FinishNodeExecution(ctx, p)

	case *interpreter.ScheduleTimer:
		return a.q.ScheduleTimer(ctx, store.ScheduleTimerParams{
			TimerID:  uuidOf(timerUUID(c.TimerID)),
			TenantID: tenantID,
			RunID:    runID,
			NodeID:   c.NodeID,
			Kind:     c.Purpose,
			FireAt:   ts(c.FireAt),
		})

	case *interpreter.CancelTimer:
		return a.q.CancelTimer(ctx, store.CancelTimerParams{
			TenantID: tenantID,
			TimerID:  uuidOf(timerUUID(c.TimerID)),
		})

	case *interpreter.PublishOutbox:
		idx := *outboxIndex
		*outboxIndex++
		// 表没有 key 列，key 并入信封（CR-22）。
		envelope, err := json.Marshal(map[string]json.RawMessage{
			"key":  jsonString(c.Key),
			"data": orNullJSON(c.Payload),
		})
		if err != nil {
			return err
		}
		return a.q.PublishOutbox(ctx, store.PublishOutboxParams{
			OutboxID:  uuidOf(outboxUUID(st.RunID, st.Seq, idx)),
			TenantID:  tenantID,
			Topic:     c.Topic,
			Payload:   envelope,
			CreatedAt: ts(at),
		})

	case *interpreter.CreateHumanTask:
		return a.q.CreateHumanTask(ctx, store.CreateHumanTaskParams{
			HumanTaskID: uuidOf(humanTaskUUID(c.HumanTaskID)),
			TenantID:    tenantID,
			RunID:       runID,
			NodeID:      c.NodeID,
			Assignee:    orEmptyJSON(c.Assignee),
			FormRef:     c.FormRef,
			DueAt:       ts(c.DueAt),
			CreatedAt:   ts(c.CreatedAt),
		})

	case *interpreter.EscalateHumanTask:
		return a.q.EscalateHumanTask(ctx, store.EscalateHumanTaskParams{
			TenantID:    tenantID,
			HumanTaskID: uuidOf(humanTaskUUID(c.HumanTaskID)),
			EscalatedTo: orNullJSONBytes(c.EscalatedTo),
		})

	case *interpreter.CloseHumanTask:
		p := store.CloseHumanTaskParams{
			TenantID:    tenantID,
			HumanTaskID: uuidOf(humanTaskUUID(c.HumanTaskID)),
			Status:      c.Status,
			Result:      orNullJSONBytes(c.Result),
			CompletedAt: ts(c.CompletedAt),
		}
		if c.DecidedBy != "" {
			decided, err := parseUUID(c.DecidedBy)
			if err != nil {
				return fmt.Errorf("decided_by: %w", err)
			}
			p.DecidedBy = decided
		}
		return a.q.CloseHumanTask(ctx, p)

	case *interpreter.ConsumeSignal:
		sigID, err := parseUUID(c.SignalID)
		if err != nil {
			return fmt.Errorf("signal_id: %w", err)
		}
		return a.q.ConsumeSignal(ctx, store.ConsumeSignalParams{
			TenantID:   tenantID,
			SignalID:   sigID,
			ConsumedAt: ts(c.At),
		})

	case *interpreter.InvokeCapability:
		return a.invokeCapability(ctx, tenantID, runID, st, c, at)

	case *interpreter.InvokeAgent:
		return a.invokeAgent(ctx, tenantID, runID, st, c, at)

	default:
		return fmt.Errorf("%w: %s", ErrUnknownCommand, cmd.Kind())
	}
}

func (a *Applier) invokeAgent(ctx context.Context, tenantID, runID pgtype.UUID, st interpreter.State, c *interpreter.InvokeAgent, at time.Time) error {
	if c.Agent == "" || c.OutputSchema == "" || c.Budget.MaxSteps < 1 || c.Budget.MaxSteps > 100 || c.Budget.MaxTokens < 1 || c.Budget.MaxCostMicroCNY < 1 || c.Budget.Timeout <= 0 {
		return fmt.Errorf("engine: invalid Agent invocation")
	}
	if !a.enqueueCapabilityTasks {
		return nil
	}
	payload, err := json.Marshal(map[string]any{
		"node_id": c.NodeID, "attempt": c.Attempt, "agent": c.Agent,
		"input": orNullJSON(c.Input), "output_schema": c.OutputSchema,
		"budget": c.Budget, "deadline": c.Deadline,
	})
	if err != nil {
		return err
	}
	attempt, err := attempt32(c.Attempt)
	if err != nil {
		return err
	}
	return a.q.EnqueueTask(ctx, store.EnqueueTaskParams{
		TaskID: uuidOf(taskUUID(st.RunID, c.NodeID, c.Attempt)), TenantID: tenantID, RunID: runID,
		NodeID: c.NodeID, Attempt: attempt, Queue: queueAgent, Payload: payload,
		RunAt: ts(at), CreatedAt: ts(at),
	})
}

// invokeCapability 是三写（CR-24），缺一不可：
//   - capability_invocations：以 idempotency_key 为主键占位，保证同一节点的所有
//     重试只对下游产生一次副作用；
//   - tasks：真正让 worker 去执行的队列行；
//   - outbox 由解释器单独发 PublishOutbox，不在此处重复。
func (a *Applier) invokeCapability(
	ctx context.Context,
	tenantID, runID pgtype.UUID,
	st interpreter.State,
	c *interpreter.InvokeCapability,
	at time.Time,
) error {
	payload, err := json.Marshal(map[string]any{
		"node_id":         c.NodeID,
		"attempt":         c.Attempt,
		"capability":      c.Capability,
		"input":           orNullJSON(c.Input),
		"idempotency_key": c.IdempotencyKey,
		"side_effect":     c.SideEffect,
		"deadline":        c.Deadline,
	})
	if err != nil {
		return err
	}

	if err := a.q.RecordCapabilityInvocation(ctx, store.RecordCapabilityInvocationParams{
		TenantID:       tenantID,
		Capability:     c.Capability,
		IdempotencyKey: c.IdempotencyKey,
		CreatedAt:      ts(at),
	}); err != nil {
		return err
	}
	if !a.enqueueCapabilityTasks {
		return nil
	}

	attempt, err := attempt32(c.Attempt)
	if err != nil {
		return err
	}

	return a.q.EnqueueTask(ctx, store.EnqueueTaskParams{
		TaskID:    uuidOf(taskUUID(st.RunID, c.NodeID, c.Attempt)),
		TenantID:  tenantID,
		RunID:     runID,
		NodeID:    c.NodeID,
		Attempt:   attempt,
		Queue:     queueCapability,
		Payload:   payload,
		RunAt:     ts(at),
		CreatedAt: ts(at),
	})
}

// appendEvent 写事件并续上哈希链（CR-20）。
func (a *Applier) appendEvent(
	ctx context.Context,
	tenantID, runID pgtype.UUID,
	c *interpreter.AppendRunEvent,
) error {
	if c.SchemaVersion < 0 || c.SchemaVersion > math.MaxInt16 {
		return ErrBadSchemaVersion
	}
	prev, err := a.readQ.LastRunEventHash(ctx, store.LastRunEventHashParams{
		TenantID: tenantID,
		RunID:    runID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		prev = make([]byte, sha256.Size) // 创世哈希：32 字节零值
	case err != nil:
		return err
	}

	payload := orEmptyJSON(c.Payload)
	canonicalPayload, err := a.readQ.CanonicalRunEventPayload(ctx, store.CanonicalRunEventPayloadParams{
		TenantID: tenantID, RunID: runID, Payload: payload,
	})
	if err != nil {
		return err
	}
	eventType := c.EventType
	if eventType == "" {
		eventType = string(c.EventKind) // 历史/手工命令仍保持原格式
	}
	return a.q.InsertRunEvent(ctx, store.InsertRunEventParams{
		TenantID:      tenantID,
		RunID:         runID,
		Seq:           c.Seq,
		CreatedAt:     ts(c.OccurredAt),
		Type:          eventType,
		SchemaVersion: int16(c.SchemaVersion),
		Payload:       payload,
		PrevHash:      prev,
		Hash:          chainHash(prev, c.Seq, eventType, []byte(canonicalPayload)),
	})
}

// chainHash 是事件链的唯一哈希定义：sha256(prev ‖ seq 大端 8 字节 ‖ type ‖ payload)。
// 改它等于让历史链全部失效，属 A5 L3。
func chainHash(prev []byte, seq int64, typ string, payload []byte) []byte {
	h := sha256.New()
	h.Write(prev)
	_ = binary.Write(h, binary.BigEndian, seq) // hash.Hash 的 Write 永不失败
	h.Write([]byte(typ))
	h.Write(payload)
	return h.Sum(nil)
}

// saveSnapshot 是整个事务里唯一带乐观锁的写入（CR-23）。
func (a *Applier) saveSnapshot(
	ctx context.Context,
	tenantID, runID pgtype.UUID,
	st interpreter.State,
	expectedVersion int64,
	at time.Time,
) error {
	snapshot, err := json.Marshal(st)
	if err != nil {
		return err
	}
	rows, err := a.readQ.UpdateRunSnapshot(ctx, store.UpdateRunSnapshotParams{
		TenantID:        tenantID,
		RunID:           runID,
		Context:         snapshot,
		LastEventSeq:    st.Seq,
		ExpectedVersion: expectedVersion,
		UpdatedAt:       ts(at),
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return fmt.Errorf("%w: run=%s expected_version=%d", ErrConcurrentUpdate, st.RunID, expectedVersion)
	}
	return nil
}

// ---------- 机械映射 ----------

// dbRunState 把解释器的小写状态映射为 wf.runs.state 的 CHECK 取值（CR-18）。
func dbRunState(s interpreter.Status) string {
	switch s {
	case interpreter.StatusPending:
		return "Pending"
	case interpreter.StatusRunning:
		return "Running"
	case interpreter.StatusWaiting:
		return "Waiting"
	case interpreter.StatusSucceeded:
		return "Succeeded"
	case interpreter.StatusFailed:
		return "Failed"
	case interpreter.StatusCancelled:
		return "Cancelled"
	default:
		return "Failed"
	}
}

// dbNodeState 把命令里的 succeeded/failed 映射为 wf.node_executions.state 的取值。
func dbNodeState(s string) string {
	if s == "succeeded" {
		return "Succeeded"
	}
	return "Failed"
}

// ---------- pgtype 便利函数 ----------

func parseUUID(s string) (pgtype.UUID, error) {
	var out pgtype.UUID
	if err := out.Scan(s); err != nil {
		return pgtype.UUID{}, fmt.Errorf("%w: %q", ErrBadID, s)
	}
	return out, nil
}

func uuidOf(b [16]byte) pgtype.UUID {
	return pgtype.UUID{Bytes: b, Valid: true}
}

func ts(t time.Time) pgtype.Timestamptz {
	if t.IsZero() {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: t, Valid: true}
}

func text(s string) pgtype.Text {
	if s == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: s, Valid: true}
}

func orEmptyJSON(b []byte) []byte {
	if len(b) == 0 {
		return []byte(`{}`)
	}
	return b
}

func orNullJSON(b []byte) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage(`null`)
	}
	return json.RawMessage(b)
}

func orNullJSONBytes(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}

func jsonString(s string) json.RawMessage {
	raw, err := json.Marshal(s)
	if err != nil {
		return json.RawMessage(`""`)
	}
	return raw
}

// attempt32 把解释器的 attempt 安全转换为数据库 int4。
// attempt 由 Retry.Max 约束，实际远小于上限；这里只是让转换不成为无检查窄化。
func attempt32(n int) (int32, error) {
	if n < 0 || n > math.MaxInt32 {
		return 0, fmt.Errorf("%w: %d", ErrBadAttempt, n)
	}
	return int32(n), nil
}
