// Original file: ../../proto/plugin/v1/plugin.proto

import type { Long } from '@grpc/proto-loader';

export interface DrainRequest {
  'deadline_unix_ms'?: (number | string | Long);
}

export interface DrainRequest__Output {
  'deadline_unix_ms': (string);
}
