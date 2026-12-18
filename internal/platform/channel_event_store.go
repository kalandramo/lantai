package platform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/channel/gateway/eventsv1"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
	"github.com/kalandramo/lantai/internal/workflow/interpreter"
	"google.golang.org/protobuf/encoding/protojson"
)

var ErrInvalidChannelEvent = errors.New("platform: invalid channel event")

type ChannelEventStore struct {
	db           *pgxpool.Pool
	actionTokens *CardActionTokenService
	now          func() time.Time
}

type channelAttachmentEventStore struct {
	base        *ChannelEventStore
	attachments []channelFileDownloadInput
}

func (s *channelAttachmentEventStore) PersistAndEnqueue(ctx context.Context, event *eventsv1.ChannelEvent) (bool, error) {
	return s.base.persistAndEnqueue(ctx, event, s.attachments)
}

func NewChannelEventStore(db *pgxpool.Pool, actionTokens ...*CardActionTokenService) (*ChannelEventStore, error) {
	if db == nil {
		return nil, errors.New("platform: channel event database is required")
	}
	var tokenService *CardActionTokenService
	if len(actionTokens) > 1 {
		return nil, errors.New("platform: at most one card action token service is allowed")
	}
	if len(actionTokens) == 1 {
		tokenService = actionTokens[0]
	}
	return &ChannelEventStore{db: db, actionTokens: tokenService, now: time.Now}, nil
}

// PersistAndEnqueue commits inbox deduplication and Trigger delivery state in
// one tenant-scoped transaction. Unmapped users are recorded as rejected and
// intentionally receive no Trigger outbox row.
func (s *ChannelEventStore) PersistAndEnqueue(ctx context.Context, event *eventsv1.ChannelEvent) (bool, error) {
	return s.persistAndEnqueue(ctx, event, nil)
}

func (s *ChannelEventStore) persistAndEnqueue(ctx context.Context, event *eventsv1.ChannelEvent, attachments []channelFileDownloadInput) (bool, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return false, err
	}
	if event == nil || event.TenantId != ec.TenantID || event.WorkspaceId != ec.WorkspaceID || event.EventId == "" {
		return false, ErrInvalidChannelEvent
	}
	payload, err := protojson.Marshal(event)
	if err != nil {
		return false, fmt.Errorf("platform: encode channel event: %w", err)
	}
	var envelope json.RawMessage = payload
	now := s.now().UTC()
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, fmt.Errorf("platform: begin channel event transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
		return false, fmt.Errorf("platform: set channel tenant: %w", err)
	}
	status := "rejected"
	if event.Sender != nil && event.Sender.Mapped {
		status = "accepted"
	}
	tag, err := tx.Exec(ctx, `INSERT INTO ch.inbound_events
		(tenant_id, channel, external_event_id, received_at, status, event_id)
		VALUES ($1::uuid, $2, $3, $4, $5, $6::uuid)
		ON CONFLICT (tenant_id, channel, external_event_id) DO NOTHING`,
		ec.TenantID, event.Channel, event.ExternalEventId, now, status, event.EventId)
	if err != nil {
		return false, fmt.Errorf("platform: persist channel inbox: %w", err)
	}
	if tag.RowsAffected() == 0 {
		if err := tx.Commit(ctx); err != nil {
			return false, fmt.Errorf("platform: commit duplicate channel event: %w", err)
		}
		return false, nil
	}
	if status == "accepted" && event.GetCardAction() != nil {
		if err := s.persistCardAction(ctx, tx, event, now); err != nil {
			return false, err
		}
	} else if status == "accepted" {
		if len(attachments) > 0 && event.GetMessage() == nil {
			return false, ErrInvalidChannelEvent
		}
		var readyAt any = now
		if len(attachments) > 0 {
			readyAt = nil
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ch.trigger_outbox
			(tenant_id, event_id, payload, created_at, next_attempt_at, ready_at)
			VALUES ($1::uuid, $2::uuid, $3::jsonb, $4, $4, $5)`, ec.TenantID, event.EventId, envelope, now, readyAt); err != nil {
			return false, fmt.Errorf("platform: enqueue channel Trigger: %w", err)
		}
		for _, attachment := range attachments {
			if _, err := tx.Exec(ctx, `INSERT INTO ch.file_downloads
				(tenant_id,event_id,message_id,file_index,file_key,filename,mime,expected_bytes,status,next_attempt_at,created_at,updated_at)
				VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,$7,$8,'pending',$9,$9,$9)`,
				ec.TenantID, event.EventId, event.GetMessage().MessageId, attachment.Index, attachment.FileKey,
				attachment.Filename, attachment.MIME, attachment.ExpectedBytes, now); err != nil {
				return false, fmt.Errorf("platform: persist channel file download: %w", err)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("platform: commit channel event: %w", err)
	}
	return true, nil
}

// persistCardAction consumes the signed token and stores its durable Signal in
// the same transaction as the channel inbox receipt. Card actions bypass the
// asynchronous Trigger outbox because their one-time token must be consumed at
// the same serialization point as the accepted callback.
func (s *ChannelEventStore) persistCardAction(ctx context.Context, tx pgx.Tx, event *eventsv1.ChannelEvent, receivedAt time.Time) error {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return err
	}
	card := event.GetCardAction()
	if card == nil || card.MessageId == "" || !validCardActionKey(card.ActionKey) ||
		card.SignalName != cardActionSignalName || card.SignalDedupKey == "" ||
		len(card.ValueJson) != 2 || string(card.ValueJson) != "{}" {
		return ErrInvalidChannelEvent
	}
	if s.actionTokens == nil {
		return ErrInvalidChannelEvent
	}
	claims, err := s.actionTokens.verify(card.ActionToken)
	if err != nil || claims.TenantID != ec.TenantID || claims.WorkspaceID != ec.WorkspaceID ||
		claims.RunID != card.RunId || claims.ActionKey != card.ActionKey || claims.SignalName != card.SignalName ||
		claims.SignalDedupKey != card.SignalDedupKey || event.Sender == nil || claims.PrincipalID != event.Sender.PrincipalId {
		return ErrInvalidChannelEvent
	}
	tenantID, err := uuid.Parse(claims.TenantID)
	if err != nil {
		return ErrInvalidChannelEvent
	}
	workspaceID, err := uuid.Parse(claims.WorkspaceID)
	if err != nil {
		return ErrInvalidChannelEvent
	}
	runID, err := uuid.Parse(claims.RunID)
	if err != nil {
		return ErrInvalidChannelEvent
	}
	taskID, err := uuid.Parse(claims.HumanTaskID)
	if err != nil {
		return ErrInvalidChannelEvent
	}
	principalID, err := uuid.Parse(claims.PrincipalID)
	if err != nil {
		return ErrInvalidChannelEvent
	}
	actorEC := ec
	actorEC.RunID = claims.RunID
	actorEC.Principal = execctx.Principal{ID: claims.PrincipalID, Kind: execctx.PrincipalUser}
	actorCtx, err := execctx.Inject(ctx, actorEC)
	if err != nil {
		return ErrInvalidChannelEvent
	}

	var runStatus, runWorkspace string
	var rawState []byte
	err = tx.QueryRow(ctx, `SELECT state,workspace_id::text,context FROM wf.runs
		WHERE tenant_id=$1::uuid AND run_id=$2::uuid FOR UPDATE`, tenantID.String(), runID.String()).Scan(&runStatus, &runWorkspace, &rawState)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidChannelEvent
		}
		return fmt.Errorf("platform: lock Run for card action: %w", err)
	}
	var state interpreter.State
	if json.Unmarshal(rawState, &state) != nil || runStatus != string(interpreter.StatusWaiting) ||
		state.Status != interpreter.StatusWaiting || state.RunID != claims.RunID || state.TenantID != tenantID.String() ||
		state.WorkspaceID != workspaceID.String() || runWorkspace != workspaceID.String() ||
		engine.HumanTaskDBID(state.PendingHumanTaskID) != taskID.String() {
		return ErrInvalidChannelEvent
	}

	var taskRunID, taskStatus string
	var assignee, escalatedTo []byte
	err = tx.QueryRow(ctx, `SELECT run_id::text,status,assignee,escalated_to FROM wf.human_tasks
		WHERE tenant_id=$1::uuid AND human_task_id=$2::uuid FOR UPDATE`, tenantID.String(), taskID.String()).Scan(&taskRunID, &taskStatus, &assignee, &escalatedTo)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidChannelEvent
		}
		return fmt.Errorf("platform: lock human task for card action: %w", err)
	}
	if taskRunID != runID.String() || (taskStatus != "open" && taskStatus != "escalated") {
		return ErrInvalidChannelEvent
	}
	assignment := assignee
	if taskStatus == "escalated" {
		assignment = escalatedTo
	}
	allowed, err := cardActionAssigneeAllows(actorCtx, tx, assignment)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrInvalidChannelEvent
	}

	tokenHash := sha256.Sum256(card.ActionToken)
	tag, err := tx.Exec(ctx, `INSERT INTO wf.card_action_uses
		(tenant_id,human_task_id,token_hash,event_id,principal_id,consumed_at)
		VALUES ($1::uuid,$2::uuid,$3,$4::uuid,$5::uuid,$6) ON CONFLICT DO NOTHING`,
		tenantID.String(), taskID.String(), tokenHash[:], event.EventId, principalID.String(), receivedAt)
	if err != nil {
		return fmt.Errorf("platform: consume card action token: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrInvalidChannelEvent
	}
	signalPayload, err := json.Marshal(map[string]any{
		"schema_version": 1, "kind": "human_task_action", "human_task_id": taskID.String(),
		"human_task_key": state.PendingHumanTaskID,
		"task_status":    claims.Decision, "action_key": claims.ActionKey, "decided_by": principalID.String(),
	})
	if err != nil {
		return err
	}
	signalID, err := uuid.NewRandom()
	if err != nil {
		return fmt.Errorf("platform: create card action Signal ID: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO wf.signals
		(signal_id,tenant_id,run_id,name,dedup_key,payload,received_at)
		VALUES ($1::uuid,$2::uuid,$3::uuid,$4,$5,$6::jsonb,$7)`,
		signalID.String(), tenantID.String(), runID.String(), claims.SignalName, claims.SignalDedupKey, signalPayload, time.UnixMilli(event.OccurredAtUnixMs).UTC()); err != nil {
		return fmt.Errorf("platform: insert card action Signal: %w", err)
	}
	return nil
}

type ChannelIdentityResolver struct{ db *pgxpool.Pool }

func NewChannelIdentityResolver(db *pgxpool.Pool) (*ChannelIdentityResolver, error) {
	if db == nil {
		return nil, errors.New("platform: channel identity database is required")
	}
	return &ChannelIdentityResolver{db: db}, nil
}

// ResolveIdentity reads one tenant's binding; tenant identity is taken from
// ExecContext and repeated in the SQL predicate for RLS defense in depth.
func (r *ChannelIdentityResolver) ResolveIdentity(ctx context.Context, channel, externalUserID string) (string, bool, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return "", false, err
	}
	if channel == "" || externalUserID == "" {
		return "", false, ErrInvalidChannelEvent
	}
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return "", false, fmt.Errorf("platform: begin channel identity lookup: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", ec.TenantID); err != nil {
		return "", false, fmt.Errorf("platform: set channel identity tenant: %w", err)
	}
	var principalID string
	err = tx.QueryRow(ctx, `SELECT principal_id::text FROM ch.identity_bindings
		WHERE tenant_id = $1::uuid AND channel = $2 AND external_user_id = $3`,
		ec.TenantID, channel, externalUserID).Scan(&principalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("platform: resolve channel identity: %w", err)
	}
	return principalID, true, nil
}
