package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/kalandramo/lantai/internal/capability/broker"
	"github.com/kalandramo/lantai/internal/execctx"
	"github.com/kalandramo/lantai/internal/workflow/engine"
)

type PostgresInvocationLedger struct{ db engine.TransactionSource }

var _ broker.InvocationLedger = (*PostgresInvocationLedger)(nil)

func NewPostgresInvocationLedger(db engine.TransactionSource) (*PostgresInvocationLedger, error) {
	if db == nil {
		return nil, errors.New("platform: invocation ledger requires database")
	}
	return &PostgresInvocationLedger{db: db}, nil
}

func (l *PostgresInvocationLedger) Acquire(ctx context.Context, ref broker.CapabilityRef, key string, inputHash [32]byte) (broker.Invocation, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil || !ec.IsNodeScoped() {
		return broker.Invocation{}, fmt.Errorf("platform: invocation ledger requires node execution context")
	}
	tenantID, err := uuid.Parse(ec.TenantID)
	if err != nil || tenantID.String() != ec.TenantID {
		return broker.Invocation{}, errors.New("platform: invalid invocation tenant")
	}
	runID, err := uuid.Parse(ec.RunID)
	if err != nil || runID.String() != ec.RunID {
		return broker.Invocation{}, errors.New("platform: invalid invocation run")
	}
	if ref.Name == "" || ref.Version < 1 || key == "" || ec.Principal.ID == "" || ec.PolicyVer == "" {
		return broker.Invocation{}, errors.New("platform: incomplete invocation identity")
	}
	capability := fmt.Sprintf("%s@%d", ref.Name, ref.Version)
	var claim broker.Invocation
	err = pgx.BeginTxFunc(ctx, l.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id',$1,true)", ec.TenantID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "INSERT INTO wf.capability_invocation_ledger (tenant_id,run_id,capability,idempotency_key,status,input_hash,principal_id,policy_ver,lease_until,fencing_token) VALUES ($1,$2,$3,$4,'in_flight',$5,$6,$7,$8,1) ON CONFLICT DO NOTHING", tenantID, runID, capability, key, inputHash[:], ec.Principal.ID, ec.PolicyVer, ec.Deadline)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			claim = broker.Invocation{Acquired: true, Token: "1", Status: "in_flight"}
			return nil
		}
		var status, principal, policy string
		var storedHash []byte
		var fence int64
		var raw []byte
		err = tx.QueryRow(ctx, "SELECT status,input_hash,principal_id,policy_ver,fencing_token,result FROM wf.capability_invocation_ledger WHERE tenant_id=$1 AND run_id=$2 AND capability=$3 AND idempotency_key=$4 FOR UPDATE", tenantID, runID, capability, key).Scan(&status, &storedHash, &principal, &policy, &fence, &raw)
		if err != nil {
			return err
		}
		if string(storedHash) != string(inputHash[:]) || principal != ec.Principal.ID || policy != ec.PolicyVer {
			return broker.ErrIdempotencyConflict
		}
		if status == "succeeded" {
			var result broker.Result
			if err := json.Unmarshal(raw, &result); err != nil {
				return fmt.Errorf("platform: invalid stored invocation result: %w", err)
			}
			claim = broker.Invocation{Status: status, Result: result}
			return nil
		}
		if status == "failed" {
			claim = broker.Invocation{Status: status}
			return nil
		}
		if status == "retryable" || status == "outcome_unknown" {
			err = tx.QueryRow(ctx, "UPDATE wf.capability_invocation_ledger SET status='in_flight',lease_until=$5,fencing_token=fencing_token+1,updated_at=clock_timestamp() WHERE tenant_id=$1 AND run_id=$2 AND capability=$3 AND idempotency_key=$4 RETURNING fencing_token", tenantID, runID, capability, key, ec.Deadline).Scan(&fence)
			if err != nil {
				return err
			}
			claim = broker.Invocation{Acquired: true, Token: strconv.FormatInt(fence, 10), Status: "in_flight"}
			return nil
		}
		var acquiredFence int64
		err = tx.QueryRow(ctx, "UPDATE wf.capability_invocation_ledger SET lease_until=$5,fencing_token=fencing_token+1,updated_at=clock_timestamp() WHERE tenant_id=$1 AND run_id=$2 AND capability=$3 AND idempotency_key=$4 AND status='in_flight' AND lease_until <= clock_timestamp() RETURNING fencing_token", tenantID, runID, capability, key, ec.Deadline).Scan(&acquiredFence)
		if err == nil {
			claim = broker.Invocation{Acquired: true, Token: strconv.FormatInt(acquiredFence, 10), Status: "in_flight"}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		claim = broker.Invocation{Status: status}
		return nil
	})
	return claim, err
}

func (l *PostgresInvocationLedger) Succeed(ctx context.Context, ref broker.CapabilityRef, key, token string, result broker.Result) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return l.finish(ctx, ref, key, token, "succeeded", raw)
}

func (l *PostgresInvocationLedger) Fail(ctx context.Context, ref broker.CapabilityRef, key, token string, class broker.ErrorClass) error {
	status := "failed"
	if class == broker.ErrorRetryable {
		status = "retryable"
	}
	if class == broker.ErrorOutcomeUnknown {
		status = "outcome_unknown"
	}
	return l.finish(ctx, ref, key, token, status, nil)
}

func (l *PostgresInvocationLedger) finish(ctx context.Context, ref broker.CapabilityRef, key, token, status string, result []byte) error {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return err
	}
	tenantID, err := uuid.Parse(ec.TenantID)
	if err != nil || tenantID.String() != ec.TenantID {
		return errors.New("platform: invalid invocation tenant")
	}
	runID, err := uuid.Parse(ec.RunID)
	if err != nil || runID.String() != ec.RunID {
		return errors.New("platform: invalid invocation run")
	}
	fence, err := strconv.ParseInt(token, 10, 64)
	if err != nil || fence < 1 {
		return errors.New("platform: invalid invocation fencing token")
	}
	capability := fmt.Sprintf("%s@%d", ref.Name, ref.Version)
	return pgx.BeginTxFunc(ctx, l.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id',$1,true)", ec.TenantID); err != nil {
			return err
		}
		ct, err := tx.Exec(ctx, "UPDATE wf.capability_invocation_ledger SET status=$6,result=$7,updated_at=clock_timestamp() WHERE tenant_id=$1 AND run_id=$2 AND capability=$3 AND idempotency_key=$4 AND fencing_token=$5 AND status='in_flight'", tenantID, runID, capability, key, fence, status, result)
		if err != nil {
			return err
		}
		if ct.RowsAffected() != 1 {
			return errors.New("platform: stale invocation fencing token")
		}
		return nil
	})
}
