// Original file: ../../proto/events/v1/channel.proto

import type { FileRef as _events_v1_FileRef, FileRef__Output as _events_v1_FileRef__Output } from '../../events/v1/FileRef.ts';

export interface Message {
  'conversation_id'?: (string);
  'conversation_kind'?: (string);
  'message_id'?: (string);
  'text'?: (string);
  'mentions_bot'?: (boolean);
  'has_file'?: (boolean);
  'files'?: (_events_v1_FileRef)[];
}

export interface Message__Output {
  'conversation_id': (string);
  'conversation_kind': (string);
  'message_id': (string);
  'text': (string);
  'mentions_bot': (boolean);
  'has_file': (boolean);
  'files': (_events_v1_FileRef__Output)[];
}
