package platform

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

const internalAuthMetadataKey = "lantai-internal-auth"
const internalAuthMaxTTL = 30 * time.Second
const internalAuthMaxBytes = 16 << 10

var ErrInvalidInternalAuth = errors.New("platform: invalid internal RPC credential")

type internalAuthClaims struct {
	RequestHash       string              `json:"request_hash"`
	ExecutionContext  execctx.ExecContext `json:"execution_context"`
	ExpiresAtUnixNano int64               `json:"expires_at_unix_nano"`
}

// InternalRPCAuth signs the complete trusted execution scope for service calls.
// Both caller and receiver must receive the same high entropy key out of band.
type InternalRPCAuth struct {
	key []byte
	now func() time.Time
}

func NewInternalRPCAuth(key []byte) (*InternalRPCAuth, error) {
	if len(key) < 32 {
		return nil, errors.New("platform: internal RPC auth key must contain at least 32 bytes")
	}
	return &InternalRPCAuth{key: append([]byte(nil), key...), now: time.Now}, nil
}

func (a *InternalRPCAuth) AttachOutgoing(ctx context.Context, method string, req proto.Message) (context.Context, error) {
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return nil, err
	}
	if ec.RunID != "" || ec.NodeID != "" || ec.Attempt != 0 {
		return nil, ErrInvalidInternalAuth
	}
	expires := a.now().Add(internalAuthMaxTTL)
	if !expires.Before(ec.Deadline) {
		return nil, ErrInvalidInternalAuth
	}
	digest, err := internalRPCRequestHash(method, req)
	if err != nil {
		return nil, ErrInvalidInternalAuth
	}
	payload, err := json.Marshal(internalAuthClaims{ExecutionContext: ec, ExpiresAtUnixNano: expires.UnixNano(), RequestHash: digest})
	if err != nil || len(payload) > internalAuthMaxBytes {
		return nil, ErrInvalidInternalAuth
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, a.key)
	_, _ = mac.Write([]byte(encoded))
	token := encoded + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	md.Set(internalAuthMetadataKey, token)
	return metadata.NewOutgoingContext(ctx, md), nil
}

func (a *InternalRPCAuth) RestoreIncoming(ctx context.Context, method string, req proto.Message) (context.Context, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return nil, ErrInvalidInternalAuth
	}
	values := md.Get(internalAuthMetadataKey)
	if len(values) != 1 || values[0] == "" || len(values[0]) > internalAuthMaxBytes*2 {
		return nil, ErrInvalidInternalAuth
	}
	encoded, signature, ok := strings.Cut(values[0], ".")
	if !ok || encoded == "" || signature == "" || strings.Contains(signature, ".") {
		return nil, ErrInvalidInternalAuth
	}
	provided, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil {
		return nil, ErrInvalidInternalAuth
	}
	mac := hmac.New(sha256.New, a.key)
	_, _ = mac.Write([]byte(encoded))
	if !hmac.Equal(provided, mac.Sum(nil)) {
		return nil, ErrInvalidInternalAuth
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(payload) > internalAuthMaxBytes {
		return nil, ErrInvalidInternalAuth
	}
	var claims internalAuthClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, ErrInvalidInternalAuth
	}
	digest, err := internalRPCRequestHash(method, req)
	if err != nil || !hmac.Equal([]byte(claims.RequestHash), []byte(digest)) {
		return nil, ErrInvalidInternalAuth
	}
	now := a.now()
	expires := time.Unix(0, claims.ExpiresAtUnixNano)
	if !now.Before(expires) || expires.Sub(now) > internalAuthMaxTTL || !now.Before(claims.ExecutionContext.Deadline) || claims.ExecutionContext.RunID != "" || claims.ExecutionContext.NodeID != "" || claims.ExecutionContext.Attempt != 0 {
		return nil, ErrInvalidInternalAuth
	}
	trusted, err := execctx.Inject(ctx, claims.ExecutionContext)
	if err != nil {
		return nil, ErrInvalidInternalAuth
	}
	return trusted, nil
}

// Bind credentials to this method and the complete request, including payload.
func internalRPCRequestHash(method string, req proto.Message) (string, error) {
	if req == nil || method == "" {
		return "", ErrInvalidInternalAuth
	}
	data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(req)
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	_, _ = digest.Write([]byte(method))
	_, _ = digest.Write(data)
	return hex.EncodeToString(digest.Sum(nil)), nil
}
