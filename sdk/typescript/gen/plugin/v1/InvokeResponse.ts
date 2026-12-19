// Original file: ../../proto/plugin/v1/plugin.proto

import type { PluginError as _plugin_v1_PluginError, PluginError__Output as _plugin_v1_PluginError__Output } from '../../plugin/v1/PluginError.ts';
import type { Long } from '@grpc/proto-loader';

export interface InvokeResponse {
  'output_json'?: (Buffer | Uint8Array | string);
  'error'?: (_plugin_v1_PluginError | null);
  'duration_ms'?: (number | string | Long);
  'usage'?: ({[key: string]: number | string | Long});
  'outcome'?: "output_json"|"error";
}

export interface InvokeResponse__Output {
  'output_json'?: (Buffer);
  'error'?: (_plugin_v1_PluginError__Output | null);
  'duration_ms': (string);
  'usage': ({[key: string]: string});
  'outcome'?: "output_json"|"error";
}
