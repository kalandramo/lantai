// Original file: ../../proto/platform/v1/trigger.proto


export interface TriggerChannelEventRequest {
  'tenant_id'?: (string);
  'event_id'?: (string);
  'payload_json'?: (Buffer | Uint8Array | string);
}

export interface TriggerChannelEventRequest__Output {
  'tenant_id': (string);
  'event_id': (string);
  'payload_json': (Buffer);
}
