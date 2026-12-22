package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
)

const capabilityAuditEventType = "capability.invocation"

type PostgresCapabilityAuditor struct{ db engine.TransactionSource }

var _ broker.Auditor = (*PostgresCapabilityAuditor)(nil)

func NewPostgresCapabilityAuditor(db engine.TransactionSource) (*PostgresCapabilityAuditor, error) {
	if db == nil {
		return nil, errors.New("platform: capability auditor requires database")
	}
	return &PostgresCapabilityAuditor{db: db}, nil
}

type capabilityAuditPayload struct {
	Capability                string `json:"capability"`
	Outcome                   string `json:"outcome"`
	ErrorCode                 string `json:"error_code,omitempty"`
	IdempotencyKeyHash        string `json:"idempotency_key_hash,omitempty"`
	CompensationSource        string `json:"compensation_source,omitempty"`
	CompensationSourceKeyHash string `json:"compensation_source_key_hash,omitempty"`
	NodeID                    string `json:"node_id"`
	Attempt                   int    `json:"attempt"`
	PrincipalID               string `json:"principal_id"`
	PrincipalKind             string `json:"principal_kind"`
	PolicyVersion             string `json:"policy_version"`
}

type capabilityAuditHashInput struct {
	Type       string                 `json:"type"`
	Payload    capabilityAuditPayload `json:"payload"`
	Seq        int64                  `json:"seq"`
	OccurredAt string                 `json:"occurred_at"`
}

func (a *PostgresCapabilityAuditor) Record(ctx context.Context, record broker.AuditRecord) (string, error) {
	ec, err := execctx.NodeFromContext(ctx)
	if err != nil {
		return "", fmt.Errorf("platform: capability audit requires node execution context: %w", err)
	}
	tenantID, err := uuid.Parse(ec.TenantID)
	if err != nil || tenantID.String() != ec.TenantID {
		return "", errors.New("platform: capability audit received invalid tenant")
	}
	runID, err := uuid.Parse(ec.RunID)
	if err != nil || runID.String() != ec.RunID {
		return "", errors.New("platform: capability audit received invalid Run")
	}
	if record.Capability == "" || record.Outcome == "" || ec.Principal.ID == "" || ec.Principal.Kind == "" || ec.PolicyVer == "" || ec.DataClass == "" {
		return "", errors.New("platform: capability audit record is incomplete")
	}
	eventID := uuid.New()
	payload := capabilityAuditPayload{
		Capability: record.Capability, Outcome: record.Outcome, ErrorCode: record.ErrorCode,
		CompensationSource: record.CompensationSource,
		NodeID:             ec.NodeID, Attempt: ec.Attempt, PrincipalID: ec.Principal.ID,
		PrincipalKind: string(ec.Principal.Kind), PolicyVersion: ec.PolicyVer,
	}
	if record.IdempotencyKey != "" {
		digest := sha256.Sum256([]byte(record.IdempotencyKey))
		payload.IdempotencyKeyHash = hex.EncodeToString(digest[:])
	}
	if record.CompensationSourceKey != "" {
		digest := sha256.Sum256([]byte(record.CompensationSourceKey))
		payload.CompensationSourceKeyHash = hex.EncodeToString(digest[:])
	}
	var principalID any
	if id, parseErr := uuid.Parse(ec.Principal.ID); parseErr == nil && id.String() == ec.Principal.ID {
		principalID = id
	}
	var seq int64
	err = pgx.BeginTxFunc(ctx, a.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id',$1,true)", ec.TenantID); err != nil {
			return err
		}
		zeroHash := make([]byte, sha256.Size)
		if _, err := tx.Exec(ctx, "INSERT INTO aud.chain_heads (tenant_id,last_seq,last_hash) VALUES ($1,0,$2) ON CONFLICT (tenant_id) DO NOTHING", tenantID, zeroHash); err != nil {
			return err
		}
		var lastSeq int64
		var prevHash []byte
		if err := tx.QueryRow(ctx, "SELECT last_seq,last_hash FROM aud.chain_heads WHERE tenant_id=$1 FOR UPDATE", tenantID).Scan(&lastSeq, &prevHash); err != nil {
			return err
		}
		if len(prevHash) != sha256.Size || lastSeq < 0 {
			return errors.New("platform: invalid capability audit chain head")
		}
		seq = lastSeq + 1
		var occurredAt time.Time
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&occurredAt); err != nil {
			return err
		}
		canonical, err := capabilityAuditCanonicalJSON(capabilityAuditHashInput{Type: capabilityAuditEventType, Payload: payload, Seq: seq, OccurredAt: occurredAt.UTC().Format(time.RFC3339Nano)})
		if err != nil {
			return err
		}
		hash := capabilityAuditHash(prevHash, canonical)
		payloadJSON, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO aud.audit_events (tenant_id,seq,occurred_at,event_id,type,schema_version,principal_id,run_id,trace_id,data_class,payload,prev_hash,hash) VALUES ($1,$2,$3,$4,$5,1,$6,$7,$8,$9,$10::jsonb,$11,$12)`, tenantID, seq, occurredAt, eventID, capabilityAuditEventType, principalID, runID, ec.TraceID, string(ec.DataClass), payloadJSON, prevHash, hash); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "UPDATE aud.chain_heads SET last_seq=$2,last_hash=$3 WHERE tenant_id=$1", tenantID, seq, hash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("platform: capability audit chain head disappeared")
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("platform: write capability audit event: %w", err)
	}
	return eventID.String(), nil
}

func capabilityAuditCanonicalJSON(value capabilityAuditHashInput) ([]byte, error) {
	payload := map[string]any{
		"attempt":        value.Payload.Attempt,
		"capability":     value.Payload.Capability,
		"node_id":        value.Payload.NodeID,
		"outcome":        value.Payload.Outcome,
		"policy_version": value.Payload.PolicyVersion,
		"principal_id":   value.Payload.PrincipalID,
		"principal_kind": value.Payload.PrincipalKind,
	}
	if value.Payload.ErrorCode != "" {
		payload["error_code"] = value.Payload.ErrorCode
	}
	if value.Payload.IdempotencyKeyHash != "" {
		payload["idempotency_key_hash"] = value.Payload.IdempotencyKeyHash
	}
	if value.Payload.CompensationSource != "" {
		payload["compensation_source"] = value.Payload.CompensationSource
	}
	if value.Payload.CompensationSourceKeyHash != "" {
		payload["compensation_source_key_hash"] = value.Payload.CompensationSourceKeyHash
	}
	envelope := map[string]any{
		"occurred_at": value.OccurredAt,
		"payload":     payload,
		"seq":         value.Seq,
		"type":        value.Type,
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(envelope); err != nil {
		return nil, err
	}
	encoded := bytes.TrimSuffix(buffer.Bytes(), []byte("\n"))
	var compact bytes.Buffer
	if err := json.Compact(&compact, encoded); err != nil {
		return nil, err
	}
	return compact.Bytes(), nil
}

func capabilityAuditHash(prevHash, canonical []byte) []byte {
	h := sha256.New()
	h.Write(prevHash)
	h.Write(canonical)
	return h.Sum(nil)
}
