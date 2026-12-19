package platform

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kalandramo/lantai/internal/channel/gateway"
	"github.com/kalandramo/lantai/internal/execctx"
	triggerv1 "github.com/kalandramo/lantai/internal/platform/triggerv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const maxChannelIngressPayload = 1 << 20

type ChannelIngressService struct {
	triggerv1.UnimplementedWorkflowTriggerServiceServer
	auth               *InternalRPCAuth
	identities         gateway.IdentityResolver
	store              *ChannelEventStore
	gateway            *gateway.Gateway
	attachmentsEnabled bool
}

func NewChannelIngressService(db *pgxpool.Pool, auth *InternalRPCAuth) (*ChannelIngressService, error) {
	if db == nil || auth == nil {
		return nil, errors.New("platform: channel ingress database and internal RPC auth are required")
	}
	identities, err := NewChannelIdentityResolver(db)
	if err != nil {
		return nil, err
	}
	actionTokens, err := NewCardActionTokenService(db, auth)
	if err != nil {
		return nil, err
	}
	store, err := NewChannelEventStore(db, actionTokens)
	if err != nil {
		return nil, err
	}
	core, err := gateway.New(identities, store)
	if err != nil {
		return nil, err
	}
	return &ChannelIngressService{auth: auth, identities: identities, store: store, gateway: core}, nil
}

var _ triggerv1.WorkflowTriggerServiceServer = (*ChannelIngressService)(nil)

func (s *ChannelIngressService) AcceptChannelEvent(ctx context.Context, req *triggerv1.AcceptChannelEventRequest) (*triggerv1.AcceptChannelEventResponse, error) {
	ctx, err := s.auth.RestoreIncoming(ctx, triggerv1.WorkflowTriggerService_AcceptChannelEvent_FullMethodName, req)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, ErrInvalidInternalAuth.Error())
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "trusted execution context required")
	}
	if req == nil || req.TenantId != ec.TenantID || len(req.EventJson) == 0 || len(req.EventJson) > maxChannelIngressPayload {
		return nil, status.Error(codes.InvalidArgument, "invalid channel ingress request")
	}
	event, attachments, err := decodeChannelIngressPayload(req.EventJson)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid channel event payload")
	}
	if event.TenantId != ec.TenantID || event.WorkspaceId != ec.WorkspaceID {
		return nil, status.Error(codes.InvalidArgument, "channel event scope differs from signed execution context")
	}
	if len(attachments) > 0 && !s.attachmentsEnabled {
		return nil, status.Error(codes.FailedPrecondition, "channel attachment processing is not configured")
	}
	ctx, cancel := context.WithDeadline(ctx, ec.Deadline)
	defer cancel()
	acceptGateway := s.gateway
	if len(attachments) > 0 {
		fileStore := &channelAttachmentEventStore{base: s.store, attachments: attachments}
		acceptGateway, err = gateway.New(s.identities, fileStore)
		if err != nil {
			return nil, status.Error(codes.Internal, "initialize channel attachment store")
		}
	}
	duplicate, err := acceptGateway.Accept(ctx, event)
	if err != nil {
		if errors.Is(err, gateway.ErrInvalidEvent) || errors.Is(err, ErrInvalidChannelEvent) {
			return nil, status.Errorf(codes.InvalidArgument, "accept channel event: %v", err)
		}
		return nil, status.Errorf(codes.Internal, "persist channel event: %v", err)
	}
	return &triggerv1.AcceptChannelEventResponse{Duplicate: duplicate}, nil
}

type DeferredChannelIngressService struct {
	triggerv1.UnimplementedWorkflowTriggerServiceServer
	service atomic.Pointer[ChannelIngressService]
}

func NewDeferredChannelIngressService() *DeferredChannelIngressService {
	return &DeferredChannelIngressService{}
}

func (d *DeferredChannelIngressService) Set(db *pgxpool.Pool, auth *InternalRPCAuth, attachmentSupport ...bool) error {
	if db == nil || auth == nil {
		d.service.Store(nil)
		return nil
	}
	service, err := NewChannelIngressService(db, auth)
	if err != nil {
		return err
	}
	service.attachmentsEnabled = len(attachmentSupport) > 0 && attachmentSupport[0]
	d.service.Store(service)
	return nil
}

func (d *DeferredChannelIngressService) AcceptChannelEvent(ctx context.Context, req *triggerv1.AcceptChannelEventRequest) (*triggerv1.AcceptChannelEventResponse, error) {
	service := d.service.Load()
	if service == nil {
		return nil, status.Error(codes.Unavailable, "channel ingress is not ready")
	}
	return service.AcceptChannelEvent(ctx, req)
}
