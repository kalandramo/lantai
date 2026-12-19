// Original file: ../../proto/plugin/v1/plugin.proto

import type { ExecContextWire as _plugin_v1_ExecContextWire, ExecContextWire__Output as _plugin_v1_ExecContextWire__Output } from '../../plugin/v1/ExecContextWire.ts';

export interface InvokeRequest {
  'ctx'?: (_plugin_v1_ExecContextWire | null);
  'kind'?: (string);
  'target'?: (string);
  'input_json'?: (Buffer | Uint8Array | string);
  'idempotency_key'?: (string);
}

export interface InvokeRequest__Output {
  'ctx': (_plugin_v1_ExecContextWire__Output | null);
  'kind': (string);
  'target': (string);
  'input_json': (Buffer);
  'idempotency_key': (string);
}
