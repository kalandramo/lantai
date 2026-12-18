// Original file: ../../proto/events/v1/channel.proto


export interface CardAction {
  'message_id'?: (string);
  'action_key'?: (string);
  'value_json'?: (Buffer | Uint8Array | string);
  'signal_name'?: (string);
  'signal_dedup_key'?: (string);
  'run_id'?: (string);
  'action_token'?: (Buffer | Uint8Array | string);
}

export interface CardAction__Output {
  'message_id': (string);
  'action_key': (string);
  'value_json': (Buffer);
  'signal_name': (string);
  'signal_dedup_key': (string);
  'run_id': (string);
  'action_token': (Buffer);
}
