// Original file: ../../proto/plugin/v1/plugin.proto

import type { Long } from '@grpc/proto-loader';

export interface BudgetWire {
  'remaining_tokens'?: (number | string | Long);
  'remaining_cost_micro_cny'?: (number | string | Long);
  'remaining_calls'?: (number);
  'remaining_ms'?: (number | string | Long);
}

export interface BudgetWire__Output {
  'remaining_tokens': (string);
  'remaining_cost_micro_cny': (string);
  'remaining_calls': (number);
  'remaining_ms': (string);
}
