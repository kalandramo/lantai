import type * as grpc from '@grpc/grpc-js';
import type { EnumTypeDefinition, MessageTypeDefinition } from '@grpc/proto-loader';

import type { BudgetWire as _plugin_v1_BudgetWire, BudgetWire__Output as _plugin_v1_BudgetWire__Output } from './plugin/v1/BudgetWire.ts';
import type { DrainRequest as _plugin_v1_DrainRequest, DrainRequest__Output as _plugin_v1_DrainRequest__Output } from './plugin/v1/DrainRequest.ts';
import type { DrainResponse as _plugin_v1_DrainResponse, DrainResponse__Output as _plugin_v1_DrainResponse__Output } from './plugin/v1/DrainResponse.ts';
import type { ExecContextWire as _plugin_v1_ExecContextWire, ExecContextWire__Output as _plugin_v1_ExecContextWire__Output } from './plugin/v1/ExecContextWire.ts';
import type { HealthRequest as _plugin_v1_HealthRequest, HealthRequest__Output as _plugin_v1_HealthRequest__Output } from './plugin/v1/HealthRequest.ts';
import type { HealthResponse as _plugin_v1_HealthResponse, HealthResponse__Output as _plugin_v1_HealthResponse__Output } from './plugin/v1/HealthResponse.ts';
import type { InvokeRequest as _plugin_v1_InvokeRequest, InvokeRequest__Output as _plugin_v1_InvokeRequest__Output } from './plugin/v1/InvokeRequest.ts';
import type { InvokeResponse as _plugin_v1_InvokeResponse, InvokeResponse__Output as _plugin_v1_InvokeResponse__Output } from './plugin/v1/InvokeResponse.ts';
import type { PluginError as _plugin_v1_PluginError, PluginError__Output as _plugin_v1_PluginError__Output } from './plugin/v1/PluginError.ts';
import type { PluginServiceClient as _plugin_v1_PluginServiceClient, PluginServiceDefinition as _plugin_v1_PluginServiceDefinition } from './plugin/v1/PluginService.ts';

type SubtypeConstructor<Constructor extends new (...args: any) => any, Subtype> = {
  new(...args: ConstructorParameters<Constructor>): Subtype;
};

export interface ProtoGrpcType {
  plugin: {
    v1: {
      BudgetWire: MessageTypeDefinition<_plugin_v1_BudgetWire, _plugin_v1_BudgetWire__Output>
      DrainRequest: MessageTypeDefinition<_plugin_v1_DrainRequest, _plugin_v1_DrainRequest__Output>
      DrainResponse: MessageTypeDefinition<_plugin_v1_DrainResponse, _plugin_v1_DrainResponse__Output>
      ErrorClass: EnumTypeDefinition
      ExecContextWire: MessageTypeDefinition<_plugin_v1_ExecContextWire, _plugin_v1_ExecContextWire__Output>
      HealthRequest: MessageTypeDefinition<_plugin_v1_HealthRequest, _plugin_v1_HealthRequest__Output>
      HealthResponse: MessageTypeDefinition<_plugin_v1_HealthResponse, _plugin_v1_HealthResponse__Output>
      InvokeRequest: MessageTypeDefinition<_plugin_v1_InvokeRequest, _plugin_v1_InvokeRequest__Output>
      InvokeResponse: MessageTypeDefinition<_plugin_v1_InvokeResponse, _plugin_v1_InvokeResponse__Output>
      PluginError: MessageTypeDefinition<_plugin_v1_PluginError, _plugin_v1_PluginError__Output>
      PluginService: SubtypeConstructor<typeof grpc.Client, _plugin_v1_PluginServiceClient> & { service: _plugin_v1_PluginServiceDefinition }
    }
  }
}
