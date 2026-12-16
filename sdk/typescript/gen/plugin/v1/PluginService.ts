// Original file: ../../proto/plugin/v1/plugin.proto

import type * as grpc from '@grpc/grpc-js'
import type { MethodDefinition } from '@grpc/proto-loader'
import type { DrainRequest as _plugin_v1_DrainRequest, DrainRequest__Output as _plugin_v1_DrainRequest__Output } from '../../plugin/v1/DrainRequest.ts';
import type { DrainResponse as _plugin_v1_DrainResponse, DrainResponse__Output as _plugin_v1_DrainResponse__Output } from '../../plugin/v1/DrainResponse.ts';
import type { HealthRequest as _plugin_v1_HealthRequest, HealthRequest__Output as _plugin_v1_HealthRequest__Output } from '../../plugin/v1/HealthRequest.ts';
import type { HealthResponse as _plugin_v1_HealthResponse, HealthResponse__Output as _plugin_v1_HealthResponse__Output } from '../../plugin/v1/HealthResponse.ts';
import type { InvokeRequest as _plugin_v1_InvokeRequest, InvokeRequest__Output as _plugin_v1_InvokeRequest__Output } from '../../plugin/v1/InvokeRequest.ts';
import type { InvokeResponse as _plugin_v1_InvokeResponse, InvokeResponse__Output as _plugin_v1_InvokeResponse__Output } from '../../plugin/v1/InvokeResponse.ts';

export interface PluginServiceClient extends grpc.Client {
  Drain(argument: _plugin_v1_DrainRequest, metadata: grpc.Metadata, options: grpc.CallOptions, callback: grpc.requestCallback<_plugin_v1_DrainResponse__Output>): grpc.ClientUnaryCall;
  Drain(argument: _plugin_v1_DrainRequest, metadata: grpc.Metadata, callback: grpc.requestCallback<_plugin_v1_DrainResponse__Output>): grpc.ClientUnaryCall;
  Drain(argument: _plugin_v1_DrainRequest, options: grpc.CallOptions, callback: grpc.requestCallback<_plugin_v1_DrainResponse__Output>): grpc.ClientUnaryCall;
  Drain(argument: _plugin_v1_DrainRequest, callback: grpc.requestCallback<_plugin_v1_DrainResponse__Output>): grpc.ClientUnaryCall;
  drain(argument: _plugin_v1_DrainRequest, metadata: grpc.Metadata, options: grpc.CallOptions, callback: grpc.requestCallback<_plugin_v1_DrainResponse__Output>): grpc.ClientUnaryCall;
  drain(argument: _plugin_v1_DrainRequest, metadata: grpc.Metadata, callback: grpc.requestCallback<_plugin_v1_DrainResponse__Output>): grpc.ClientUnaryCall;
  drain(argument: _plugin_v1_DrainRequest, options: grpc.CallOptions, callback: grpc.requestCallback<_plugin_v1_DrainResponse__Output>): grpc.ClientUnaryCall;
  drain(argument: _plugin_v1_DrainRequest, callback: grpc.requestCallback<_plugin_v1_DrainResponse__Output>): grpc.ClientUnaryCall;

  Health(argument: _plugin_v1_HealthRequest, metadata: grpc.Metadata, options: grpc.CallOptions, callback: grpc.requestCallback<_plugin_v1_HealthResponse__Output>): grpc.ClientUnaryCall;
  Health(argument: _plugin_v1_HealthRequest, metadata: grpc.Metadata, callback: grpc.requestCallback<_plugin_v1_HealthResponse__Output>): grpc.ClientUnaryCall;
  Health(argument: _plugin_v1_HealthRequest, options: grpc.CallOptions, callback: grpc.requestCallback<_plugin_v1_HealthResponse__Output>): grpc.ClientUnaryCall;
  Health(argument: _plugin_v1_HealthRequest, callback: grpc.requestCallback<_plugin_v1_HealthResponse__Output>): grpc.ClientUnaryCall;
  health(argument: _plugin_v1_HealthRequest, metadata: grpc.Metadata, options: grpc.CallOptions, callback: grpc.requestCallback<_plugin_v1_HealthResponse__Output>): grpc.ClientUnaryCall;
  health(argument: _plugin_v1_HealthRequest, metadata: grpc.Metadata, callback: grpc.requestCallback<_plugin_v1_HealthResponse__Output>): grpc.ClientUnaryCall;
  health(argument: _plugin_v1_HealthRequest, options: grpc.CallOptions, callback: grpc.requestCallback<_plugin_v1_HealthResponse__Output>): grpc.ClientUnaryCall;
  health(argument: _plugin_v1_HealthRequest, callback: grpc.requestCallback<_plugin_v1_HealthResponse__Output>): grpc.ClientUnaryCall;

  Invoke(argument: _plugin_v1_InvokeRequest, metadata: grpc.Metadata, options: grpc.CallOptions, callback: grpc.requestCallback<_plugin_v1_InvokeResponse__Output>): grpc.ClientUnaryCall;
  Invoke(argument: _plugin_v1_InvokeRequest, metadata: grpc.Metadata, callback: grpc.requestCallback<_plugin_v1_InvokeResponse__Output>): grpc.ClientUnaryCall;
  Invoke(argument: _plugin_v1_InvokeRequest, options: grpc.CallOptions, callback: grpc.requestCallback<_plugin_v1_InvokeResponse__Output>): grpc.ClientUnaryCall;
  Invoke(argument: _plugin_v1_InvokeRequest, callback: grpc.requestCallback<_plugin_v1_InvokeResponse__Output>): grpc.ClientUnaryCall;
  invoke(argument: _plugin_v1_InvokeRequest, metadata: grpc.Metadata, options: grpc.CallOptions, callback: grpc.requestCallback<_plugin_v1_InvokeResponse__Output>): grpc.ClientUnaryCall;
  invoke(argument: _plugin_v1_InvokeRequest, metadata: grpc.Metadata, callback: grpc.requestCallback<_plugin_v1_InvokeResponse__Output>): grpc.ClientUnaryCall;
  invoke(argument: _plugin_v1_InvokeRequest, options: grpc.CallOptions, callback: grpc.requestCallback<_plugin_v1_InvokeResponse__Output>): grpc.ClientUnaryCall;
  invoke(argument: _plugin_v1_InvokeRequest, callback: grpc.requestCallback<_plugin_v1_InvokeResponse__Output>): grpc.ClientUnaryCall;

}

export interface PluginServiceHandlers extends grpc.UntypedServiceImplementation {
  Drain: grpc.handleUnaryCall<_plugin_v1_DrainRequest__Output, _plugin_v1_DrainResponse>;

  Health: grpc.handleUnaryCall<_plugin_v1_HealthRequest__Output, _plugin_v1_HealthResponse>;

  Invoke: grpc.handleUnaryCall<_plugin_v1_InvokeRequest__Output, _plugin_v1_InvokeResponse>;

}

export interface PluginServiceDefinition extends grpc.ServiceDefinition {
  Drain: MethodDefinition<_plugin_v1_DrainRequest, _plugin_v1_DrainResponse, _plugin_v1_DrainRequest__Output, _plugin_v1_DrainResponse__Output>
  Health: MethodDefinition<_plugin_v1_HealthRequest, _plugin_v1_HealthResponse, _plugin_v1_HealthRequest__Output, _plugin_v1_HealthResponse__Output>
  Invoke: MethodDefinition<_plugin_v1_InvokeRequest, _plugin_v1_InvokeResponse, _plugin_v1_InvokeRequest__Output, _plugin_v1_InvokeResponse__Output>
}
