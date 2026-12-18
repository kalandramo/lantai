import type * as grpc from '@grpc/grpc-js';
import type { MessageTypeDefinition } from '@grpc/proto-loader';

import type { CardAction as _events_v1_CardAction, CardAction__Output as _events_v1_CardAction__Output } from './events/v1/CardAction.ts';
import type { ChannelEvent as _events_v1_ChannelEvent, ChannelEvent__Output as _events_v1_ChannelEvent__Output } from './events/v1/ChannelEvent.ts';
import type { FileRef as _events_v1_FileRef, FileRef__Output as _events_v1_FileRef__Output } from './events/v1/FileRef.ts';
import type { Message as _events_v1_Message, Message__Output as _events_v1_Message__Output } from './events/v1/Message.ts';
import type { Sender as _events_v1_Sender, Sender__Output as _events_v1_Sender__Output } from './events/v1/Sender.ts';

type SubtypeConstructor<Constructor extends new (...args: any) => any, Subtype> = {
  new(...args: ConstructorParameters<Constructor>): Subtype;
};

export interface ProtoGrpcType {
  events: {
    v1: {
      CardAction: MessageTypeDefinition<_events_v1_CardAction, _events_v1_CardAction__Output>
      ChannelEvent: MessageTypeDefinition<_events_v1_ChannelEvent, _events_v1_ChannelEvent__Output>
      FileRef: MessageTypeDefinition<_events_v1_FileRef, _events_v1_FileRef__Output>
      Message: MessageTypeDefinition<_events_v1_Message, _events_v1_Message__Output>
      Sender: MessageTypeDefinition<_events_v1_Sender, _events_v1_Sender__Output>
    }
  }
}
