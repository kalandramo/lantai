// Original file: ../../proto/platform/v1/trigger.proto

import type * as grpc from '@grpc/grpc-js'
import type { MethodDefinition } from '@grpc/proto-loader'
import type { AcceptChannelEventRequest as _platform_v1_AcceptChannelEventRequest, AcceptChannelEventRequest__Output as _platform_v1_AcceptChannelEventRequest__Output } from '../../platform/v1/AcceptChannelEventRequest.ts';
import type { AcceptChannelEventResponse as _platform_v1_AcceptChannelEventResponse, AcceptChannelEventResponse__Output as _platform_v1_AcceptChannelEventResponse__Output } from '../../platform/v1/AcceptChannelEventResponse.ts';
import type { TriggerChannelEventRequest as _platform_v1_TriggerChannelEventRequest, TriggerChannelEventRequest__Output as _platform_v1_TriggerChannelEventRequest__Output } from '../../platform/v1/TriggerChannelEventRequest.ts';
import type { TriggerChannelEventResponse as _platform_v1_TriggerChannelEventResponse, TriggerChannelEventResponse__Output as _platform_v1_TriggerChannelEventResponse__Output } from '../../platform/v1/TriggerChannelEventResponse.ts';

export interface WorkflowTriggerServiceClient extends grpc.Client {
  AcceptChannelEvent(argument: _platform_v1_AcceptChannelEventRequest, metadata: grpc.Metadata, options: grpc.CallOptions, callback: grpc.requestCallback<_platform_v1_AcceptChannelEventResponse__Output>): grpc.ClientUnaryCall;
  AcceptChannelEvent(argument: _platform_v1_AcceptChannelEventRequest, metadata: grpc.Metadata, callback: grpc.requestCallback<_platform_v1_AcceptChannelEventResponse__Output>): grpc.ClientUnaryCall;
  AcceptChannelEvent(argument: _platform_v1_AcceptChannelEventRequest, options: grpc.CallOptions, callback: grpc.requestCallback<_platform_v1_AcceptChannelEventResponse__Output>): grpc.ClientUnaryCall;
  AcceptChannelEvent(argument: _platform_v1_AcceptChannelEventRequest, callback: grpc.requestCallback<_platform_v1_AcceptChannelEventResponse__Output>): grpc.ClientUnaryCall;
  acceptChannelEvent(argument: _platform_v1_AcceptChannelEventRequest, metadata: grpc.Metadata, options: grpc.CallOptions, callback: grpc.requestCallback<_platform_v1_AcceptChannelEventResponse__Output>): grpc.ClientUnaryCall;
  acceptChannelEvent(argument: _platform_v1_AcceptChannelEventRequest, metadata: grpc.Metadata, callback: grpc.requestCallback<_platform_v1_AcceptChannelEventResponse__Output>): grpc.ClientUnaryCall;
  acceptChannelEvent(argument: _platform_v1_AcceptChannelEventRequest, options: grpc.CallOptions, callback: grpc.requestCallback<_platform_v1_AcceptChannelEventResponse__Output>): grpc.ClientUnaryCall;
  acceptChannelEvent(argument: _platform_v1_AcceptChannelEventRequest, callback: grpc.requestCallback<_platform_v1_AcceptChannelEventResponse__Output>): grpc.ClientUnaryCall;

  TriggerChannelEvent(argument: _platform_v1_TriggerChannelEventRequest, metadata: grpc.Metadata, options: grpc.CallOptions, callback: grpc.requestCallback<_platform_v1_TriggerChannelEventResponse__Output>): grpc.ClientUnaryCall;
  TriggerChannelEvent(argument: _platform_v1_TriggerChannelEventRequest, metadata: grpc.Metadata, callback: grpc.requestCallback<_platform_v1_TriggerChannelEventResponse__Output>): grpc.ClientUnaryCall;
  TriggerChannelEvent(argument: _platform_v1_TriggerChannelEventRequest, options: grpc.CallOptions, callback: grpc.requestCallback<_platform_v1_TriggerChannelEventResponse__Output>): grpc.ClientUnaryCall;
  TriggerChannelEvent(argument: _platform_v1_TriggerChannelEventRequest, callback: grpc.requestCallback<_platform_v1_TriggerChannelEventResponse__Output>): grpc.ClientUnaryCall;
  triggerChannelEvent(argument: _platform_v1_TriggerChannelEventRequest, metadata: grpc.Metadata, options: grpc.CallOptions, callback: grpc.requestCallback<_platform_v1_TriggerChannelEventResponse__Output>): grpc.ClientUnaryCall;
  triggerChannelEvent(argument: _platform_v1_TriggerChannelEventRequest, metadata: grpc.Metadata, callback: grpc.requestCallback<_platform_v1_TriggerChannelEventResponse__Output>): grpc.ClientUnaryCall;
  triggerChannelEvent(argument: _platform_v1_TriggerChannelEventRequest, options: grpc.CallOptions, callback: grpc.requestCallback<_platform_v1_TriggerChannelEventResponse__Output>): grpc.ClientUnaryCall;
  triggerChannelEvent(argument: _platform_v1_TriggerChannelEventRequest, callback: grpc.requestCallback<_platform_v1_TriggerChannelEventResponse__Output>): grpc.ClientUnaryCall;

}

export interface WorkflowTriggerServiceHandlers extends grpc.UntypedServiceImplementation {
  AcceptChannelEvent: grpc.handleUnaryCall<_platform_v1_AcceptChannelEventRequest__Output, _platform_v1_AcceptChannelEventResponse>;

  TriggerChannelEvent: grpc.handleUnaryCall<_platform_v1_TriggerChannelEventRequest__Output, _platform_v1_TriggerChannelEventResponse>;

}

export interface WorkflowTriggerServiceDefinition extends grpc.ServiceDefinition {
  AcceptChannelEvent: MethodDefinition<_platform_v1_AcceptChannelEventRequest, _platform_v1_AcceptChannelEventResponse, _platform_v1_AcceptChannelEventRequest__Output, _platform_v1_AcceptChannelEventResponse__Output>
  TriggerChannelEvent: MethodDefinition<_platform_v1_TriggerChannelEventRequest, _platform_v1_TriggerChannelEventResponse, _platform_v1_TriggerChannelEventRequest__Output, _platform_v1_TriggerChannelEventResponse__Output>
}
