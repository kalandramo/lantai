// Original file: ../../proto/plugin/v1/plugin.proto


// Original file: ../../proto/plugin/v1/plugin.proto

export const _plugin_v1_HealthResponse_State = {
  STATE_UNSPECIFIED: 'STATE_UNSPECIFIED',
  STATE_STARTING: 'STATE_STARTING',
  STATE_READY: 'STATE_READY',
  STATE_DRAINING: 'STATE_DRAINING',
  STATE_UNHEALTHY: 'STATE_UNHEALTHY',
} as const;

export type _plugin_v1_HealthResponse_State =
  | 'STATE_UNSPECIFIED'
  | 0
  | 'STATE_STARTING'
  | 1
  | 'STATE_READY'
  | 2
  | 'STATE_DRAINING'
  | 3
  | 'STATE_UNHEALTHY'
  | 4

export type _plugin_v1_HealthResponse_State__Output = typeof _plugin_v1_HealthResponse_State[keyof typeof _plugin_v1_HealthResponse_State]

export interface HealthResponse {
  'state'?: (_plugin_v1_HealthResponse_State);
  'inflight'?: (number);
  'version'?: (string);
}

export interface HealthResponse__Output {
  'state': (_plugin_v1_HealthResponse_State__Output);
  'inflight': (number);
  'version': (string);
}
