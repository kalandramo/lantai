package platform

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/execctx"
)

const (
	cardActionSignalName  = "human_task.completed"
	cardActionTokenMaxTTL = 30 * 24 * time.Hour
	cardActionTokenMaxLen = 16 << 10
)

var ErrInvalidCardActionToken = errors.New("platform: invalid card action token")

type CardActionTokenService struct {
	db  *pgxpool.Pool
	key []byte
	now func() time.Time
}

type CardActionIssue struct {
	HumanTaskID string
	ActionKey   string
	Decision    string
}

// CardActionCredential contains the signed token and the card fields whose
// values the receiver will compare against its signed claims.
type CardActionCredential struct {
	Token       string
	RunID       string
	HumanTaskID string
	ActionKey   string
	SignalName  string
	DedupKey    string
	Decision    string
	ExpiresAt   time.Time
}

type cardActionTokenClaims struct {
	Version         int    `json:"version"`
	TokenID         string `json:"token_id"`
	TenantID        string `json:"tenant_id"`
	WorkspaceID     string `json:"workspace_id"`
	RunID           string `json:"run_id"`
	HumanTaskID     string `json:"human_task_id"`
	PrincipalID     string `json:"principal_id"`
	ActionKey       string `json:"action_key"`
	SignalName      string `json:"signal_name"`
	SignalDedupKey  string `json:"signal_dedup_key"`
	Decision        string `json:"decision"`
	IssuedAtUnixNS  int64  `json:"issued_at_unix_nano"`
	ExpiresAtUnixNS int64  `json:"expires_at_unix_nano"`
}

func NewCardActionTokenService(db *pgxpool.Pool, auth *InternalRPCAuth) (*CardActionTokenService, error) {
	if db == nil || auth == nil {
		return nil, errors.New("platform: card action token database and internal RPC auth are required")
	}
	return &CardActionTokenService{db: db, key: deriveCardActionKey(auth.key), now: time.Now}, nil
}

// Issue creates one action token for the Principal in ExecContext after checking
// that Principal against the human task's current assignee snapshot.
func (s *CardActionTokenService) Issue(ctx context.Context, input CardActionIssue) (CardActionCredential, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return CardActionCredential{}, err
	}
	tenantID, err := uuid.Parse(ec.TenantID)
	if err != nil || ec.WorkspaceID == "" || ec.Principal.Kind != execctx.PrincipalUser || !validCardActionKey(input.ActionKey) ||
		(input.Decision != "completed" && input.Decision != "rejected") {
		return CardActionCredential{}, ErrInvalidCardActionToken
	}
	workspaceID, err := uuid.Parse(ec.WorkspaceID)
	if err != nil {
		return CardActionCredential{}, ErrInvalidCardActionToken
	}
	principalID, err := uuid.Parse(ec.Principal.ID)
	if err != nil {
		return CardActionCredential{}, ErrInvalidCardActionToken
	}
	humanTaskID, err := uuid.Parse(input.HumanTaskID)
	if err != nil {
		return CardActionCredential{}, ErrInvalidCardActionToken
	}

	now := s.now().UTC()
	expiresAt := now.Add(cardActionTokenMaxTTL)
	tokenID, err := uuid.NewRandom()
	if err != nil {
		return CardActionCredential{}, fmt.Errorf("platform: create card action token ID: %w", err)
	}
	claims := cardActionTokenClaims{
		Version: 1, TokenID: tokenID.String(), TenantID: tenantID.String(), WorkspaceID: workspaceID.String(),
		HumanTaskID: humanTaskID.String(), PrincipalID: principalID.String(), ActionKey: input.ActionKey,
		SignalName: cardActionSignalName, SignalDedupKey: tokenID.String(), Decision: input.Decision,
		IssuedAtUnixNS: now.UnixNano(), ExpiresAtUnixNS: expiresAt.UnixNano(),
	}

	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return CardActionCredential{}, fmt.Errorf("platform: begin card action token issue: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, "SELECT set_config('lantai.tenant_id', $1, true)", tenantID.String()); err != nil {
		return CardActionCredential{}, err
	}
	var runID, taskStatus, taskWorkspace string
	var assignee, escalatedTo []byte
	err = tx.QueryRow(ctx, `SELECT h.run_id::text,h.status,h.assignee,h.escalated_to,r.workspace_id::text
		FROM wf.human_tasks AS h
		JOIN wf.runs AS r ON r.tenant_id=h.tenant_id AND r.run_id=h.run_id
		WHERE h.tenant_id=$1::uuid AND h.human_task_id=$2::uuid
		FOR SHARE OF h`, tenantID.String(), humanTaskID.String()).Scan(&runID, &taskStatus, &assignee, &escalatedTo, &taskWorkspace)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CardActionCredential{}, ErrInvalidCardActionToken
		}
		return CardActionCredential{}, fmt.Errorf("platform: load human task for card token: %w", err)
	}
	if taskWorkspace != workspaceID.String() || (taskStatus != "open" && taskStatus != "escalated") {
		return CardActionCredential{}, ErrInvalidCardActionToken
	}
	assignment := assignee
	if taskStatus == "escalated" {
		assignment = escalatedTo
	}
	allowed, err := cardActionAssigneeAllows(ctx, tx, assignment)
	if err != nil {
		return CardActionCredential{}, err
	}
	if !allowed {
		return CardActionCredential{}, ErrInvalidCardActionToken
	}
	claims.RunID = runID
	token, err := s.sign(claims)
	if err != nil {
		return CardActionCredential{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CardActionCredential{}, fmt.Errorf("platform: commit card action token issue: %w", err)
	}
	return CardActionCredential{Token: token, RunID: runID, HumanTaskID: humanTaskID.String(), ActionKey: input.ActionKey, SignalName: claims.SignalName, DedupKey: claims.SignalDedupKey, Decision: input.Decision, ExpiresAt: expiresAt}, nil
}

func (s *CardActionTokenService) verify(token []byte) (cardActionTokenClaims, error) {
	if len(token) == 0 || len(token) > cardActionTokenMaxLen {
		return cardActionTokenClaims{}, ErrInvalidCardActionToken
	}
	parts := strings.Split(string(token), ".")
	if len(parts) != 3 || parts[0] != "v1" || parts[1] == "" || parts[2] == "" {
		return cardActionTokenClaims{}, ErrInvalidCardActionToken
	}
	provided, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return cardActionTokenClaims{}, ErrInvalidCardActionToken
	}
	mac := hmac.New(sha256.New, s.key)
	_, _ = mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(provided, mac.Sum(nil)) {
		return cardActionTokenClaims{}, ErrInvalidCardActionToken
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(payload) > cardActionTokenMaxLen {
		return cardActionTokenClaims{}, ErrInvalidCardActionToken
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	var claims cardActionTokenClaims
	if err := decoder.Decode(&claims); err != nil {
		return cardActionTokenClaims{}, ErrInvalidCardActionToken
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return cardActionTokenClaims{}, ErrInvalidCardActionToken
	}
	if !validCardActionClaims(claims, s.now().UTC()) {
		return cardActionTokenClaims{}, ErrInvalidCardActionToken
	}
	return claims, nil
}

func (s *CardActionTokenService) sign(claims cardActionTokenClaims) (string, error) {
	payload, err := json.Marshal(claims)
	if err != nil || len(payload) > cardActionTokenMaxLen {
		return "", ErrInvalidCardActionToken
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	signed := "v1." + encoded
	mac := hmac.New(sha256.New, s.key)
	_, _ = mac.Write([]byte(signed))
	token := signed + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if len(token) > cardActionTokenMaxLen {
		return "", ErrInvalidCardActionToken
	}
	return token, nil
}

func validCardActionClaims(claims cardActionTokenClaims, now time.Time) bool {
	if claims.Version != 1 || claims.SignalName != cardActionSignalName || claims.SignalDedupKey != claims.TokenID ||
		(claims.Decision != "completed" && claims.Decision != "rejected") || !validCardActionKey(claims.ActionKey) {
		return false
	}
	for _, value := range []string{claims.TokenID, claims.TenantID, claims.WorkspaceID, claims.RunID, claims.HumanTaskID, claims.PrincipalID} {
		if _, err := uuid.Parse(value); err != nil {
			return false
		}
	}
	issued := time.Unix(0, claims.IssuedAtUnixNS)
	expires := time.Unix(0, claims.ExpiresAtUnixNS)
	return claims.ExpiresAtUnixNS > claims.IssuedAtUnixNS && expires.Sub(issued) <= cardActionTokenMaxTTL &&
		!issued.After(now.Add(time.Minute)) && now.Before(expires)
}

func validCardActionKey(key string) bool {
	if key == "" || len(key) > 128 || strings.TrimSpace(key) != key {
		return false
	}
	for _, r := range key {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		digit := r >= '0' && r <= '9'
		if !letter && !digit && !strings.ContainsRune("_.-", r) {
			return false
		}
	}
	return true
}

func cardActionAssigneeAllows(ctx context.Context, tx pgx.Tx, assignment []byte) (bool, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return false, err
	}
	tenantID, err := uuid.Parse(ec.TenantID)
	if err != nil {
		return false, ErrInvalidCardActionToken
	}
	workspaceID, err := uuid.Parse(ec.WorkspaceID)
	if err != nil {
		return false, ErrInvalidCardActionToken
	}
	principalID, err := uuid.Parse(ec.Principal.ID)
	if err != nil || ec.Principal.Kind != execctx.PrincipalUser {
		return false, ErrInvalidCardActionToken
	}
	if len(assignment) == 0 || !json.Valid(assignment) {
		return false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(assignment, &fields); err != nil || len(fields) != 1 {
		return false, nil
	}
	if raw, ok := fields["user"]; ok {
		var assigned string
		if err := json.Unmarshal(raw, &assigned); err != nil {
			return false, nil
		}
		assignedID, err := uuid.Parse(assigned)
		if err != nil {
			return false, nil
		}
		return assignedID == principalID, nil
	}
	if raw, ok := fields["role"]; ok {
		var role string
		if err := json.Unmarshal(raw, &role); err != nil || strings.TrimSpace(role) == "" {
			return false, nil
		}
		var allowed bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM cp.members
			WHERE tenant_id=$1::uuid AND workspace_id=$2::uuid AND principal_id=$3::uuid AND role=$4
		)`, tenantID.String(), workspaceID.String(), principalID.String(), role).Scan(&allowed)
		if err != nil {
			return false, fmt.Errorf("platform: authorize card action role: %w", err)
		}
		return allowed, nil
	}
	return false, nil
}

func deriveCardActionKey(internalKey []byte) []byte {
	// HKDF-SHA256 with an application-specific salt and info separates this
	// signing key from InternalRPCAuth even though both share one root secret.
	extract := hmac.New(sha256.New, []byte("lantai/card-action-token/v1"))
	_, _ = extract.Write(internalKey)
	prk := extract.Sum(nil)
	expand := hmac.New(sha256.New, prk)
	_, _ = expand.Write([]byte("signature-key"))
	_, _ = expand.Write([]byte{1})
	return expand.Sum(nil)
}
