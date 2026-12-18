// Original file: ../../proto/events/v1/channel.proto

import type { Long } from '@grpc/proto-loader';

export interface FileRef {
  'file_id'?: (string);
  'name'?: (string);
  'size_bytes'?: (number | string | Long);
  'mime'?: (string);
}

export interface FileRef__Output {
  'file_id': (string);
  'name': (string);
  'size_bytes': (string);
  'mime': (string);
}
