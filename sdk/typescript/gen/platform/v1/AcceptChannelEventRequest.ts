// Original file: ../../proto/platform/v1/trigger.proto


export interface AcceptChannelEventRequest {
  'tenant_id'?: (string);
  'event_json'?: (Buffer | Uint8Array | string);
}

export interface AcceptChannelEventRequest__Output {
  'tenant_id': (string);
  'event_json': (Buffer);
}
