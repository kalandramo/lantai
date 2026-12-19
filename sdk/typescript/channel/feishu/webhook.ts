import { z } from "zod";

const HeaderSchema = z.strictObject({
  event_id: z.string().min(1),
  event_type: z.string().min(1),
  tenant_key: z.string().min(1),
  token: z.string().min(1),
  app_id: z.string().optional(),
  create_time: z.string().optional(),
});
const EventEnvelopeSchema = z.strictObject({
  schema: z.string().optional(),
  header: HeaderSchema,
  event: z.record(z.string(), z.unknown()),
});
const ChallengeSchema = z.strictObject({
  type: z.literal("url_verification"),
  token: z.string().min(1),
  challenge: z.string().min(1),
});
const EncryptedEnvelopeSchema = z.strictObject({ encrypt: z.string().min(1) });
const MessageEventSchema = z.object({
  sender: z.object({
    sender_id: z.object({ open_id: z.string().min(1) }),
  }),
  message: z.object({
    message_id: z.string().min(1),
    chat_id: z.string().min(1),
    chat_type: z.enum(["p2p", "group"]),
    message_type: z.string().min(1),
    content: z.string(),
    mentions: z.array(z.object({
      id: z.object({ open_id: z.string().optional() }).optional(),
    })).optional(),
  }),
});
const CardActionValueSchema = z.strictObject({
  lantai_action_token: z.string().min(1),
  lantai_run_id: z.string().uuid(),
  lantai_signal_name: z.literal("human_task.completed"),
  lantai_signal_dedup_key: z.string().uuid(),
});
const CardActionEventSchema = z.object({
  context: z.object({
    open_message_id: z.string().min(1).optional(),
    open_chat_id: z.string().min(1).optional(),
  }).optional(),
  open_message_id: z.string().min(1).optional(),
  open_chat_id: z.string().min(1).optional(),
  action_time: z.union([z.string().min(1), z.number().finite()]).optional(),
  token: z.string().min(1).optional(),
  operator: z.object({ open_id: z.string().min(1) }),
  action: z.object({
    value: z.unknown(),
    tag: z.string().min(1),
    name: z.string().min(1).optional(),
    option: z.string().optional(),
  }),
});

export type FeishuWebhookResult =
  | { kind: "challenge"; challenge: string }
  | {
    kind: "event";
    eventId: string;
    eventType: string;
    tenantKey: string;
    appId?: string;
    createTime: string;
    event: Record<string, unknown>;
  }
  | { kind: "reject"; status: 400 | 401 | 405 | 413; code: string };

export type FeishuWebhookInput = {
  body: Uint8Array;
  headers: Readonly<Record<string, string>>;
  verificationToken: string;
  encryptKey?: string;
  maxBodyBytes?: number;
};

export type NormalizedFeishuMessage = {
  kind: "message";
  senderOpenId: string;
  conversationId: string;
  conversationKind: "direct" | "group";
  messageId: string;
  occurredAtUnixMs: number;
  text: string;
  mentionsBot: boolean;
  fileKey: string | null;
};
export type NormalizedFeishuCardAction = {
  kind: "card_action";
  senderOpenId: string;
  messageId: string;
  conversationId: string;
  occurredAtUnixMs: number;
  actionKey: string;
  valueJson: "{}";
  signalName: "human_task.completed";
  signalDedupKey: string;
  runId: string;
  actionToken: string;
};
export type MessageNormalization =
  | NormalizedFeishuMessage
  | {
    kind: "reject";
    code: "invalid_message" | "unsupported_message_type" | "invalid_timestamp";
  };
export type CardActionNormalization =
  | NormalizedFeishuCardAction
  | { kind: "reject"; code: "invalid_card_action" | "invalid_timestamp" };
export type FeishuTriggerDecision =
  | { kind: "trigger"; message: NormalizedFeishuMessage }
  | { kind: "ignore"; reason: "group_not_addressed" };

// Webhook headers use Unix seconds while Feishu long-connection message
// envelopes can provide Unix milliseconds. Keep the wire contract in
// milliseconds without multiplying an already-millisecond value again.
function normalizeUnixTimestampMs(input: string): number | null {
  const raw = Number(input);
  if (!Number.isSafeInteger(raw) || raw < 0) return null;
  if (raw >= 100_000_000_000) return raw;
  if (raw > Number.MAX_SAFE_INTEGER / 1000) return null;
  return raw * 1000;
}

export function decideFeishuMessageTrigger(input: {
  message: NormalizedFeishuMessage;
  keywords: readonly string[];
}): FeishuTriggerDecision {
  const { message } = input;
  if (message.conversationKind === "direct" || message.mentionsBot) {
    return { kind: "trigger", message };
  }
  const text = message.text.toLowerCase();
  const keywordMatched = input.keywords.some((keyword) => {
    const normalized = keyword.trim().toLowerCase();
    return normalized !== "" && text.includes(normalized);
  });
  return keywordMatched
    ? { kind: "trigger", message }
    : { kind: "ignore", reason: "group_not_addressed" };
}

export function normalizeFeishuMessage(input: {
  event: unknown;
  createTime: string;
  botOpenId: string;
}): MessageNormalization {
  const parsed = MessageEventSchema.safeParse(input.event);
  if (!parsed.success) {
    return { kind: "reject", code: "invalid_message" };
  }
  const occurredAtUnixMs = normalizeUnixTimestampMs(input.createTime);
  if (occurredAtUnixMs === null) {
    return { kind: "reject", code: "invalid_timestamp" };
  }
  const { message } = parsed.data;
  let text = "";
  let fileKey: string | null = null;
  if (message.message_type === "text") {
    let content: unknown;
    try {
      content = JSON.parse(message.content);
    } catch {
      return { kind: "reject", code: "invalid_message" };
    }
    const textContent = z.object({ text: z.string() }).safeParse(content);
    if (!textContent.success) {
      return { kind: "reject", code: "invalid_message" };
    }
    text = textContent.data.text;
  } else if (message.message_type === "file") {
    let content: unknown;
    try {
      content = JSON.parse(message.content);
    } catch {
      return { kind: "reject", code: "invalid_message" };
    }
    const fileContent = z.object({ file_key: z.string().min(1) }).safeParse(
      content,
    );
    if (!fileContent.success) {
      return { kind: "reject", code: "invalid_message" };
    }
    fileKey = fileContent.data.file_key;
  } else {
    return { kind: "reject", code: "unsupported_message_type" };
  }
  return {
    kind: "message",
    senderOpenId: parsed.data.sender.sender_id.open_id,
    conversationId: message.chat_id,
    conversationKind: message.chat_type === "p2p" ? "direct" : "group",
    messageId: message.message_id,
    occurredAtUnixMs,
    text,
    mentionsBot: input.botOpenId !== "" &&
      (message.mentions ?? []).some((mention) =>
        mention.id?.open_id === input.botOpenId
      ),
    fileKey,
  };
}

export function normalizeFeishuCardAction(input: {
  event: unknown;
  createTime: string;
}): CardActionNormalization {
  const parsed = CardActionEventSchema.safeParse(input.event);
  if (!parsed.success) return { kind: "reject", code: "invalid_card_action" };
  const occurredAtUnixMs = normalizeUnixTimestampMs(
    input.createTime || String(parsed.data.action_time || ""),
  );
  if (occurredAtUnixMs === null) {
    return { kind: "reject", code: "invalid_timestamp" };
  }
  const value = CardActionValueSchema.safeParse(parsed.data.action.value);
  const messageId = parsed.data.context?.open_message_id ??
    parsed.data.open_message_id;
  const chatId = parsed.data.context?.open_chat_id ?? parsed.data.open_chat_id;
  if (!value.success || messageId === undefined || chatId === undefined) {
    return { kind: "reject", code: "invalid_card_action" };
  }
  const actionKey = parsed.data.action.name;
  if (actionKey === undefined || parsed.data.action.tag !== "button") {
    return { kind: "reject", code: "invalid_card_action" };
  }
  return {
    kind: "card_action",
    senderOpenId: parsed.data.operator.open_id,
    messageId,
    conversationId: chatId,
    occurredAtUnixMs,
    actionKey,
    valueJson: "{}",
    signalName: value.data.lantai_signal_name,
    signalDedupKey: value.data.lantai_signal_dedup_key,
    runId: value.data.lantai_run_id,
    actionToken: value.data.lantai_action_token,
  };
}

export async function parseFeishuWebhook(
  input: FeishuWebhookInput,
): Promise<FeishuWebhookResult> {
  if (input.encryptKey !== undefined && input.encryptKey.length === 0) {
    return { kind: "reject", status: 401, code: "invalid_configuration" };
  }
  const maxBodyBytes = input.maxBodyBytes ?? 1 << 20;
  if (input.body.byteLength > maxBodyBytes) {
    return { kind: "reject", status: 413, code: "body_too_large" };
  }
  const decoder = new TextDecoder("utf-8", { fatal: true });
  let raw: unknown;
  try {
    raw = JSON.parse(decoder.decode(input.body));
  } catch {
    return { kind: "reject", status: 400, code: "invalid_json" };
  }

  let envelope: unknown = raw;
  let signed = false;
  if (input.encryptKey !== undefined) {
    const encrypted = EncryptedEnvelopeSchema.safeParse(raw);
    if (encrypted.success) {
      const signature = header(input.headers, "x-lark-signature");
      signed = await verifySignature({
        timestamp: header(input.headers, "x-lark-request-timestamp"),
        nonce: header(input.headers, "x-lark-request-nonce"),
        encryptKey: input.encryptKey,
        body: input.body,
        signature,
      });
      try {
        envelope = JSON.parse(
          decoder.decode(
            await decryptEvent(input.encryptKey, encrypted.data.encrypt),
          ),
        );
      } catch {
        return {
          kind: "reject",
          status: 400,
          code: "invalid_encrypted_payload",
        };
      }
    }
  }

  const challenge = ChallengeSchema.safeParse(envelope);
  if (challenge.success) {
    if (!constantTimeEqual(challenge.data.token, input.verificationToken)) {
      return { kind: "reject", status: 401, code: "invalid_token" };
    }
    return { kind: "challenge", challenge: challenge.data.challenge };
  }

  const event = EventEnvelopeSchema.safeParse(envelope);
  if (!event.success) {
    return { kind: "reject", status: 400, code: "invalid_event" };
  }
  if (!constantTimeEqual(event.data.header.token, input.verificationToken)) {
    return { kind: "reject", status: 401, code: "invalid_token" };
  }
  if (input.encryptKey !== undefined && !signed) {
    const validSignature = await verifySignature({
      timestamp: header(input.headers, "x-lark-request-timestamp"),
      nonce: header(input.headers, "x-lark-request-nonce"),
      encryptKey: input.encryptKey,
      body: input.body,
      signature: header(input.headers, "x-lark-signature"),
    });
    if (!validSignature) {
      return { kind: "reject", status: 401, code: "invalid_signature" };
    }
  }
  return {
    kind: "event",
    eventId: event.data.header.event_id,
    eventType: event.data.header.event_type,
    tenantKey: event.data.header.tenant_key,
    ...(event.data.header.app_id === undefined
      ? {}
      : { appId: event.data.header.app_id }),
    createTime: event.data.header.create_time ?? "",
    event: event.data.event,
  };
}

async function verifySignature(input: {
  timestamp: string;
  nonce: string;
  encryptKey: string;
  body: Uint8Array;
  signature: string;
}): Promise<boolean> {
  if (
    !input.timestamp || !input.nonce || !/^[0-9a-f]{64}$/i.test(input.signature)
  ) {
    return false;
  }
  const source = new TextEncoder().encode(
    input.timestamp + input.nonce + input.encryptKey,
  );
  const signed = new Uint8Array(source.byteLength + input.body.byteLength);
  signed.set(source);
  signed.set(input.body, source.byteLength);
  const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", signed));
  const expected = hexToBytes(input.signature);
  let difference = 0;
  for (let i = 0; i < digest.byteLength; i++) {
    difference |= digest[i]! ^ expected[i]!;
  }
  return difference === 0;
}

async function decryptEvent(
  encryptKey: string,
  encoded: string,
): Promise<Uint8Array> {
  const payload = Uint8Array.from(atob(encoded), (char) => char.charCodeAt(0));
  if (payload.byteLength < 32 || (payload.byteLength - 16) % 16 !== 0) {
    throw new Error("invalid ciphertext");
  }
  const keyBytes = await crypto.subtle.digest(
    "SHA-256",
    new TextEncoder().encode(encryptKey),
  );
  const key = await crypto.subtle.importKey("raw", keyBytes, "AES-CBC", false, [
    "decrypt",
  ]);
  const plaintext = new Uint8Array(
    await crypto.subtle.decrypt(
      { name: "AES-CBC", iv: payload.subarray(0, 16) },
      key,
      payload.subarray(16),
    ),
  );
  if (plaintext.byteLength < 24) throw new Error("invalid message framing");
  const messageLength = new DataView(
    plaintext.buffer,
    plaintext.byteOffset,
    plaintext.byteLength,
  ).getUint32(16, false);
  const messageStart = 20;
  const messageEnd = messageStart + messageLength;
  if (messageEnd > plaintext.byteLength) {
    throw new Error("invalid message length");
  }
  return plaintext.slice(messageStart, messageEnd);
}

function header(
  headers: Readonly<Record<string, string>>,
  name: string,
): string {
  const entry = Object.entries(headers).find(([key]) =>
    key.toLowerCase() === name
  );
  return entry?.[1] ?? "";
}
function hexToBytes(hex: string): Uint8Array {
  const bytes = new Uint8Array(hex.length / 2);
  for (let i = 0; i < bytes.length; i++) {
    bytes[i] = Number.parseInt(hex.slice(i * 2, i * 2 + 2), 16);
  }
  return bytes;
}
function constantTimeEqual(left: string, right: string): boolean {
  const a = new TextEncoder().encode(left);
  const b = new TextEncoder().encode(right);
  if (a.byteLength !== b.byteLength) return false;
  let difference = 0;
  for (let i = 0; i < a.byteLength; i++) difference |= a[i]! ^ b[i]!;
  return difference === 0;
}
