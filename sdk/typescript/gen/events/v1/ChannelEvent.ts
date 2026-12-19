// Original file: ../../proto/events/v1/channel.proto

import type { Sender as _events_v1_Sender, Sender__Output as _events_v1_Sender__Output } from '../../events/v1/Sender.ts';
import type { Message as _events_v1_Message, Message__Output as _events_v1_Message__Output } from '../../events/v1/Message.ts';
import type { CardAction as _events_v1_CardAction, CardAction__Output as _events_v1_CardAction__Output } from '../../events/v1/CardAction.ts';
import type { Long } from '@grpc/proto-loader';

export interface ChannelEvent {
  'event_id'?: (string);
  'channel'?: (string);
  'external_event_id'?: (string);
  'tenant_id'?: (string);
  'workspace_id'?: (string);
  'occurred_at_unix_ms'?: (number | string | Long);
  'sender'?: (_events_v1_Sender | null);
  'message'?: (_events_v1_Message | null);
  'card_action'?: (_events_v1_CardAction | null);
  'body'?: "message"|"card_action";
}

export interface ChannelEvent__Output {
  'event_id': (string);
  'channel': (string);
  'external_event_id': (string);
  'tenant_id': (string);
  'workspace_id': (string);
  'occurred_at_unix_ms': (string);
  'sender': (_events_v1_Sender__Output | null);
  'message'?: (_events_v1_Message__Output | null);
  'card_action'?: (_events_v1_CardAction__Output | null);
  'body'?: "message"|"card_action";
}
