package egressproxy

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
)

const maxTokenBytes = 16 << 10
const maxTokenLifetime = time.Minute

type tokenClaims struct {
	ExecutionContext  execctx.ExecContext `json:"execution_context"`
	Policy            Policy              `json:"policy"`
	ExpiresAtUnixNano int64               `json:"expires_at_unix_nano"`
}

// TokenAuthorizer issues short-lived host credentials and verifies them at the
// proxy boundary. The signing key must remain in trusted host processes.
type TokenAuthorizer struct {
	key []byte
	now func() time.Time
}

func NewTokenAuthorizer(key []byte) (*TokenAuthorizer, error) {
	if len(key) < 32 {
		return nil, errors.New("egress proxy: token signing key must be at least 32 bytes")
	}
	return &TokenAuthorizer{key: append([]byte(nil), key...), now: time.Now}, nil
}

// Issue binds a credential to the node execution context and its resolved
// egress policy. Its lifetime cannot extend beyond the execution deadline.
func (a *TokenAuthorizer) Issue(ctx context.Context, policy Policy, ttl time.Duration) (string, error) {
	ec, err := execctx.NodeFromContext(ctx)
	if err != nil {
		return "", ErrDenied
	}
	now := a.now()
	expiresAt := now.Add(ttl)
	if ttl <= 0 || ttl > maxTokenLifetime || !expiresAt.Before(ec.Deadline) || len(policy.Hosts) == 0 || len(policy.Ports) == 0 {
		return "", ErrDenied
	}
	claims := tokenClaims{ExecutionContext: ec, Policy: policy, ExpiresAtUnixNano: expiresAt.UnixNano()}
	payload, err := json.Marshal(claims)
	if err != nil || len(payload) > maxTokenBytes {
		return "", ErrDenied
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, a.key)
	_, _ = mac.Write([]byte(encoded))
	return encoded + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// Authorize verifies the host signature and restores the signed node context.
func (a *TokenAuthorizer) Authorize(ctx context.Context, token string) (context.Context, Policy, error) {
	if token == "" || len(token) > maxTokenBytes*2 {
		return nil, Policy{}, ErrDenied
	}
	encoded, signature, ok := strings.Cut(token, ".")
	if !ok || encoded == "" || signature == "" || strings.Contains(signature, ".") {
		return nil, Policy{}, ErrDenied
	}
	providedMAC, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil {
		return nil, Policy{}, ErrDenied
	}
	mac := hmac.New(sha256.New, a.key)
	_, _ = mac.Write([]byte(encoded))
	if !hmac.Equal(providedMAC, mac.Sum(nil)) {
		return nil, Policy{}, ErrDenied
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(payload) > maxTokenBytes {
		return nil, Policy{}, ErrDenied
	}
	var claims tokenClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, Policy{}, ErrDenied
	}
	now := a.now()
	expiresAt := time.Unix(0, claims.ExpiresAtUnixNano)
	if !now.Before(expiresAt) || !now.Before(claims.ExecutionContext.Deadline) || expiresAt.After(claims.ExecutionContext.Deadline) || len(claims.Policy.Hosts) == 0 || len(claims.Policy.Ports) == 0 {
		return nil, Policy{}, ErrDenied
	}
	trustedContext, err := execctx.Inject(ctx, claims.ExecutionContext)
	if err != nil {
		return nil, Policy{}, ErrDenied
	}
	return trustedContext, claims.Policy, nil
}
