package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	eventsv1 "github.com/kalandramo/lantai/internal/channel/gateway/eventsv1"
	"github.com/kalandramo/lantai/internal/execctx"
	triggerv1 "github.com/kalandramo/lantai/internal/platform/triggerv1"
	"github.com/kalandramo/lantai/internal/workflow/dsl"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	"github.com/kalandramo/lantai/internal/workflow/port"
	"github.com/kalandramo/lantai/pkg/cel"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
)

const maxChannelTriggerPayload = 1 << 20

var ErrInvalidChannelTrigger = errors.New("platform: invalid channel Trigger request")

type ChannelTriggerService struct {
	triggerv1.UnimplementedWorkflowTriggerServiceServer
	db          *pgxpool.Pool
	auth        *InternalRPCAuth
	evaluator   *cel.Runtime
	interpreter *interpreter.Interpreter
	backend     port.Backend
	now         func() time.Time
}

func NewChannelTriggerService(db *pgxpool.Pool, auth *InternalRPCAuth, backends ...port.Backend) (*ChannelTriggerService, error) {
	if db == nil || auth == nil {
		return nil, errors.New("platform: Trigger database and internal RPC auth are required")
	}
	evaluator, err := cel.NewRuntime()
	if err != nil {
		return nil, err
	}
	it := interpreter.New(workflowEvaluator{runtime: evaluator})
	var backend port.Backend
	if len(backends) > 0 {
		backend = backends[0]
	}
	if backend == nil {
		backend, err = NewPostgresWorkflowBackend(db)
		if err != nil {
			return nil, err
		}
	}
	return &ChannelTriggerService{db: db, auth: auth, evaluator: evaluator, interpreter: it, backend: backend, now: time.Now}, nil
}

var _ triggerv1.WorkflowTriggerServiceServer = (*ChannelTriggerService)(nil)

func (s *ChannelTriggerService) TriggerChannelEvent(ctx context.Context, req *triggerv1.TriggerChannelEventRequest) (*triggerv1.TriggerChannelEventResponse, error) {
	var err error
	ctx, err = s.auth.RestoreIncoming(ctx, triggerv1.WorkflowTriggerService_TriggerChannelEvent_FullMethodName, req)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, ErrInvalidInternalAuth.Error())
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "trusted execution context required")
	}
	if req == nil || req.TenantId != ec.TenantID || req.EventId == "" || len(req.PayloadJson) == 0 || len(req.PayloadJson) > maxChannelTriggerPayload || ec.RunID != "" || ec.NodeID != "" || ec.Attempt != 0 {
		return nil, status.Error(codes.InvalidArgument, ErrInvalidChannelTrigger.Error())
	}
	if _, err := uuid.Parse(req.EventId); err != nil {
		return nil, status.Error(codes.InvalidArgument, ErrInvalidChannelTrigger.Error())
	}
	event := new(eventsv1.ChannelEvent)
	if err := protojson.Unmarshal(req.PayloadJson, event); err != nil {
		return nil, status.Error(codes.InvalidArgument, ErrInvalidChannelTrigger.Error())
	}
	if event.EventId != req.EventId || event.TenantId != ec.TenantID || event.WorkspaceId != ec.WorkspaceID || event.Sender == nil || !event.Sender.Mapped || event.Sender.PrincipalId == "" || event.OccurredAtUnixMs <= 0 || event.Channel == "" {
		return nil, status.Error(codes.InvalidArgument, ErrInvalidChannelTrigger.Error())
	}
	if _, err := uuid.Parse(event.Sender.PrincipalId); err != nil {
		return nil, status.Error(codes.InvalidArgument, ErrInvalidChannelTrigger.Error())
	}
	ctx, cancel := context.WithDeadline(ctx, ec.Deadline)
	defer cancel()
	if event.GetMessage() == nil {
		return nil, status.Error(codes.Unimplemented, "card actions are accepted through channel ingress")
	}
	triggerData, err := channelTriggerData(event)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, ErrInvalidChannelTrigger.Error())
	}
	canonical, err := (protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}).Marshal(event)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, ErrInvalidChannelTrigger.Error())
	}
	payloadHash := sha256.Sum256(canonical)
	at := time.UnixMilli(event.OccurredAtUnixMs).UTC()
	runIDs := make([]string, 0)
	duplicate := false

	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "INSERT INTO wf.trigger_inbox (tenant_id,event_id,payload_hash,run_ids,received_at) VALUES ($1::uuid,$2::uuid,$3,'[]'::jsonb,$4) ON CONFLICT (tenant_id,event_id) DO NOTHING", ec.TenantID, req.EventId, payloadHash[:], s.now().UTC())
		if err != nil {
			return fmt.Errorf("insert Trigger receipt: %w", err)
		}
		if tag.RowsAffected() == 0 {
			var storedHash, storedRunIDs []byte
			if err := tx.QueryRow(ctx, "SELECT payload_hash,run_ids FROM wf.trigger_inbox WHERE tenant_id=$1::uuid AND event_id=$2::uuid", ec.TenantID, req.EventId).Scan(&storedHash, &storedRunIDs); err != nil {
				return err
			}
			if !bytes.Equal(storedHash, payloadHash[:]) {
				return ErrInvalidChannelTrigger
			}
			if err := json.Unmarshal(storedRunIDs, &runIDs); err != nil {
				return fmt.Errorf("decode Trigger receipt runs: %w", err)
			}
			duplicate = true
			return nil
		}

		targets, err := s.matchingTargets(ctx, tx, event.Channel, triggerData)
		if err != nil {
			return err
		}
		for _, target := range targets {
			runID := uuid.NewSHA1(uuid.NameSpaceURL, []byte("lantai:channel:"+ec.TenantID+":"+req.EventId+":"+target.triggerID)).String()
			runEC := ec
			runEC.RunID = runID
			runEC.NodeID = ""
			runEC.Attempt = 0
			runEC.Principal = execctx.Principal{ID: event.Sender.PrincipalId, Kind: execctx.PrincipalUser}
			runEC.TraceID = req.EventId
			runCtx, err := execctx.Inject(ctx, runEC)
			if err != nil {
				return fmt.Errorf("build channel Run context: %w", err)
			}
			inputs, err := json.Marshal(map[string]any{"$lantai_trigger": triggerData, "inputs": map[string]any{}})
			if err != nil {
				return err
			}
			executionContext, err := execctx.MarshalRunSnapshot(runCtx)
			if err != nil {
				return fmt.Errorf("marshal channel Run context: %w", err)
			}
			request := port.StartRequest{
				RunID: port.RunID(runID), FlowID: target.flowID, FlowName: target.flow.Name,
				FlowVersion: target.flow.Version, StartNode: target.flow.Start, TriggerID: target.triggerID,
				Definition: target.definition, Inputs: inputs, ExecutionContext: executionContext, ExecutionBackend: target.executionBackend, OccurredAt: at,
			}
			if transactional, ok := s.backend.(transactionalWorkflowBackend); ok {
				if _, err := transactional.startTx(runCtx, tx, request); err != nil {
					return fmt.Errorf("start channel Run: %w", err)
				}
			} else if _, err := s.backend.Start(runCtx, request); err != nil {
				return fmt.Errorf("start channel Run: %w", err)
			}
			runIDs = append(runIDs, runID)
		}
		encodedRunIDs, err := json.Marshal(runIDs)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE wf.trigger_inbox SET run_ids=$3::jsonb WHERE tenant_id=$1::uuid AND event_id=$2::uuid", ec.TenantID, req.EventId, encodedRunIDs)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrInvalidChannelTrigger) {
			return nil, status.Error(codes.InvalidArgument, ErrInvalidChannelTrigger.Error())
		}
		return nil, status.Errorf(codes.Internal, "process channel Trigger: %v", err)
	}
	return &triggerv1.TriggerChannelEventResponse{RunIds: runIDs, Duplicate: duplicate}, nil
}

// channelTriggerData presents the channel event in the stable DSL shape. The
// protobuf oneof is transport representation; CEL sees a direct message or
// card_action object under trigger.
func channelTriggerData(event *eventsv1.ChannelEvent) (map[string]any, error) {
	if event == nil || event.Sender == nil {
		return nil, ErrInvalidChannelTrigger
	}
	encoded, err := (protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}).Marshal(event)
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if err := json.Unmarshal(encoded, &data); err != nil {
		return nil, err
	}
	data["occurred_at_unix_ms"] = event.OccurredAtUnixMs
	data["principal"] = map[string]any{"id": event.Sender.PrincipalId, "kind": string(execctx.PrincipalUser)}
	if message := event.GetMessage(); message != nil {
		fields := data["message"].(map[string]any)
		files := make([]any, 0, len(message.Files))
		for _, file := range message.Files {
			files = append(files, map[string]any{"file_id": file.GetFileId(), "name": file.GetName(), "size_bytes": file.GetSizeBytes(), "mime": file.GetMime()})
		}
		fields["files"] = files
	}
	return data, nil
}

// DeferredChannelTriggerService lets bald register the RPC before lifecycle
// components start. WorkflowRuntimeComponent supplies the ready pool at Start.
type DeferredChannelTriggerService struct {
	triggerv1.UnimplementedWorkflowTriggerServiceServer
	service atomic.Pointer[ChannelTriggerService]
}

func NewDeferredChannelTriggerService() *DeferredChannelTriggerService {
	return &DeferredChannelTriggerService{}
}

func (d *DeferredChannelTriggerService) Set(db *pgxpool.Pool, auth *InternalRPCAuth, backends ...port.Backend) error {
	if db == nil || auth == nil {
		d.service.Store(nil)
		return nil
	}
	service, err := NewChannelTriggerService(db, auth, backends...)
	if err != nil {
		return err
	}
	d.service.Store(service)
	return nil
}

func (d *DeferredChannelTriggerService) TriggerChannelEvent(ctx context.Context, req *triggerv1.TriggerChannelEventRequest) (*triggerv1.TriggerChannelEventResponse, error) {
	service := d.service.Load()
	if service == nil {
		return nil, status.Error(codes.Unavailable, "workflow runtime is not ready")
	}
	return service.TriggerChannelEvent(ctx, req)
}

type channelTriggerTarget struct {
	triggerID        string
	flowID           string
	flow             *interpreter.Flow
	definition       json.RawMessage
	executionBackend string
}

func (s *ChannelTriggerService) matchingTargets(ctx context.Context, tx pgx.Tx, channel string, triggerData map[string]any) ([]channelTriggerTarget, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, "SELECT t.trigger_id::text,t.flow_id::text,t.flow_version,f.name,fv.definition,t.config FROM cp.triggers AS t JOIN cp.apps AS a ON a.tenant_id=t.tenant_id AND a.app_id=t.app_id JOIN cp.flows AS f ON f.tenant_id=t.tenant_id AND f.flow_id=t.flow_id AND f.workspace_id=a.workspace_id JOIN cp.flow_versions AS fv ON fv.tenant_id=t.tenant_id AND fv.flow_id=t.flow_id AND fv.version=t.flow_version WHERE t.tenant_id=$1::uuid AND a.workspace_id=$2::uuid AND t.type='channel.message' AND t.enabled=true ORDER BY t.trigger_id", ec.TenantID, ec.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("load channel Triggers: %w", err)
	}
	type rowData struct {
		triggerID, flowID, name string
		version                 int64
		definition              []byte
		config                  []byte
	}
	var candidates []rowData
	for rows.Next() {
		var item rowData
		if err := rows.Scan(&item.triggerID, &item.flowID, &item.version, &item.name, &item.definition, &item.config); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	targets := make([]channelTriggerTarget, 0, len(candidates))
	for _, candidate := range candidates {
		var triggerConfig struct {
			ExecutionBackend string `json:"execution_backend"`
		}
		if len(candidate.config) > 0 && string(candidate.config) != "null" {
			if err := json.Unmarshal(candidate.config, &triggerConfig); err != nil {
				return nil, fmt.Errorf("decode Trigger config %s: %w", candidate.triggerID, err)
			}
			if triggerConfig.ExecutionBackend != "" {
				if _, err := port.ResolveExecutionBackend(triggerConfig.ExecutionBackend, port.ExecutionBackendPostgres); err != nil {
					return nil, fmt.Errorf("trigger %s: %w", candidate.triggerID, err)
				}
			}
		}
		var definition dsl.Flow
		if err := json.Unmarshal(candidate.definition, &definition); err != nil {
			return nil, fmt.Errorf("decode FlowVersion %s: %w", candidate.flowID, err)
		}
		if definition.Metadata.Name != candidate.name {
			return nil, fmt.Errorf("FlowVersion name mismatch for %s", candidate.flowID)
		}
		if findings := dsl.Check(&definition, dsl.Options{Expr: s.evaluator}); dsl.HasError(findings) {
			for _, finding := range findings {
				if finding.Level == dsl.LevelError {
					return nil, fmt.Errorf("FlowVersion %s failed DSL validation: %s", candidate.flowID, finding)
				}
			}
			return nil, fmt.Errorf("FlowVersion %s failed DSL validation", candidate.flowID)
		}
		for _, flowTrigger := range definition.Triggers {
			if flowTrigger.Type != "channel.message" || flowTrigger.Channel != channel {
				continue
			}
			if flowTrigger.When != "" {
				value, err := s.evaluator.Eval(ctx, flowTrigger.When, map[string]any{"trigger": triggerData, "inputs": map[string]any{}, "nodes": map[string]any{}, "run": map[string]any{}, "item": nil, "loop": map[string]any{}, "env": map[string]any{}})
				if err != nil {
					return nil, fmt.Errorf("evaluate channel Trigger %s: %w", flowTrigger.ID, err)
				}
				matched, ok := value.(bool)
				if !ok {
					return nil, fmt.Errorf("channel Trigger %s when returned %T, want bool", flowTrigger.ID, value)
				}
				if !matched {
					continue
				}
			}
			var compiled *interpreter.Flow
			if flowTrigger.Start == "" {
				compiled, err = engine.Compile(&definition, candidate.version)
			} else {
				compiled, err = engine.CompileWithStart(&definition, candidate.version, flowTrigger.Start)
			}
			if err != nil {
				return nil, fmt.Errorf("compile channel Trigger %s: %w", flowTrigger.ID, err)
			}
			targets = append(targets, channelTriggerTarget{triggerID: candidate.triggerID, flowID: candidate.flowID, flow: compiled, definition: json.RawMessage(bytes.Clone(candidate.definition)), executionBackend: triggerConfig.ExecutionBackend})
			break
		}
	}
	return targets, nil
}
