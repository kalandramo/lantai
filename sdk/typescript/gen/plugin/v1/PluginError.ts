// Original file: ../../proto/plugin/v1/plugin.proto

import type { ErrorClass as _plugin_v1_ErrorClass, ErrorClass__Output as _plugin_v1_ErrorClass__Output } from '../../plugin/v1/ErrorClass.ts';

export interface PluginError {
  'class'?: (_plugin_v1_ErrorClass);
  'code'?: (string);
  'message'?: (string);
}

export interface PluginError__Output {
  'class': (_plugin_v1_ErrorClass__Output);
  'code': (string);
  'message': (string);
}
