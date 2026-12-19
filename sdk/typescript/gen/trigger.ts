import type * as grpc from '@grpc/grpc-js';
import type { MessageTypeDefinition } from '@grpc/proto-loader';

import type { AcceptChannelEventRequest as _platform_v1_AcceptChannelEventRequest, AcceptChannelEventRequest__Output as _platform_v1_AcceptChannelEventRequest__Output } from './platform/v1/AcceptChannelEventRequest.ts';
import type { AcceptChannelEventResponse as _platform_v1_AcceptChannelEventResponse, AcceptChannelEventResponse__Output as _platform_v1_AcceptChannelEventResponse__Output } from './platform/v1/AcceptChannelEventResponse.ts';
import type { TriggerChannelEventRequest as _platform_v1_TriggerChannelEventRequest, TriggerChannelEventRequest__Output as _platform_v1_TriggerChannelEventRequest__Output } from './platform/v1/TriggerChannelEventRequest.ts';
import type { TriggerChannelEventResponse as _platform_v1_TriggerChannelEventResponse, TriggerChannelEventResponse__Output as _platform_v1_TriggerChannelEventResponse__Output } from './platform/v1/TriggerChannelEventResponse.ts';
import type { WorkflowTriggerServiceClient as _platform_v1_WorkflowTriggerServiceClient, WorkflowTriggerServiceDefinition as _platform_v1_WorkflowTriggerServiceDefinition } from './platform/v1/WorkflowTriggerService.ts';

type SubtypeConstructor<Constructor extends new (...args: any) => any, Subtype> = {
  new(...args: ConstructorParameters<Constructor>): Subtype;
};

export interface ProtoGrpcType {
  platform: {
    v1: {
      AcceptChannelEventRequest: MessageTypeDefinition<_platform_v1_AcceptChannelEventRequest, _platform_v1_AcceptChannelEventRequest__Output>
      AcceptChannelEventResponse: MessageTypeDefinition<_platform_v1_AcceptChannelEventResponse, _platform_v1_AcceptChannelEventResponse__Output>
      TriggerChannelEventRequest: MessageTypeDefinition<_platform_v1_TriggerChannelEventRequest, _platform_v1_TriggerChannelEventRequest__Output>
      TriggerChannelEventResponse: MessageTypeDefinition<_platform_v1_TriggerChannelEventResponse, _platform_v1_TriggerChannelEventResponse__Output>
      WorkflowTriggerService: SubtypeConstructor<typeof grpc.Client, _platform_v1_WorkflowTriggerServiceClient> & { service: _platform_v1_WorkflowTriggerServiceDefinition }
    }
  }
}
