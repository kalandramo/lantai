// Original file: ../../proto/plugin/v1/plugin.proto

import type { BudgetWire as _plugin_v1_BudgetWire, BudgetWire__Output as _plugin_v1_BudgetWire__Output } from '../../plugin/v1/BudgetWire.ts';
import type { Long } from '@grpc/proto-loader';

export interface ExecContextWire {
  'tenant_id'?: (string);
  'workspace_id'?: (string);
  'principal_id'?: (string);
  'principal_kind'?: (string);
  'run_id'?: (string);
  'node_id'?: (string);
  'attempt'?: (number);
  'trace_id'?: (string);
  'policy_ver'?: (string);
  'data_class'?: (string);
  'deadline_unix_ms'?: (number | string | Long);
  'budget'?: (_plugin_v1_BudgetWire | null);
}

export interface ExecContextWire__Output {
  'tenant_id': (string);
  'workspace_id': (string);
  'principal_id': (string);
  'principal_kind': (string);
  'run_id': (string);
  'node_id': (string);
  'attempt': (number);
  'trace_id': (string);
  'policy_ver': (string);
  'data_class': (string);
  'deadline_unix_ms': (string);
  'budget': (_plugin_v1_BudgetWire__Output | null);
}
