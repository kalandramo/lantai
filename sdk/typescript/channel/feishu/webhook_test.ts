import {
  decideFeishuMessageTrigger,
  normalizeFeishuCardAction,
  normalizeFeishuMessage,
  parseFeishuWebhook,
} from "./webhook.ts";
import {
  deliverFeishuLongConnectionEvent,
  normalizeFeishuLongConnectionEvent,
  normalizeFeishuLongConnectionMessage,
  startFeishuLongConnection,
} from "./long_connection.ts";
const token = "verification-token";
const encryptKey = "0123456789abcdef0123456789abcdef";

Deno.test("long connection fails closed when credentials are missing", async () => {
  const controller = new AbortController();
  try {
    await startFeishuLongConnection({
      appId: "",
      appSecret: "secret",
      botOpenId: "bot-1",
      keywords: [],
      signal: controller.signal,
      onEvent: async () => {},
      onError: () => {},
    });
    throw new Error("expected startup to reject");
  } catch (error) {
    if (
      !(error instanceof Error) ||
      !error.message.includes("requires app credentials")
    ) {
      throw error;
    }
  }
});

Deno.test("long connection rejects startup after cancellation", async () => {
  const controller = new AbortController();
  controller.abort();
  try {
    await startFeishuLongConnection({
      appId: "cli_0123456789abcdef",
      appSecret: "secret",
      botOpenId: "bot-1",
      keywords: [],
      signal: controller.signal,
      onEvent: async () => {},
      onError: () => {},
    });
    throw new Error("expected startup to reject");
  } catch (error) {
    if (!(error instanceof DOMException) || error.name !== "AbortError") {
      throw error;
    }
  }
});

Deno.test("long connection messages share the Feishu normalization and trigger rules", () => {
  const result = normalizeFeishuLongConnectionMessage({
    event: {
      event_id: "evt-1",
      tenant_key: "tenant-key-1",
      app_id: "cli_0123456789abcdef",
      sender: { sender_id: { open_id: "user-1" } },
      message: {
        message_id: "message-1",
        chat_id: "chat-1",
        chat_type: "group",
        message_type: "text",
        content: JSON.stringify({ text: "please review this" }),
        create_time: "1760000000",
        mentions: [],
      },
    },
    botOpenId: "bot-1",
    keywords: ["review"],
  });
  assertEquals(result.kind, "trigger");
  if (result.kind === "trigger") {
    assertEquals(result.externalEventId, "evt-1");
    assertEquals(result.tenantKey, "tenant-key-1");
    assertEquals(result.appId, "cli_0123456789abcdef");
    assertEquals(result.message.messageId, "message-1");
    assertEquals(result.message.occurredAtUnixMs, 1760000000000);
  }
});

Deno.test("long connection preserves millisecond message timestamps", () => {
  const result = normalizeFeishuLongConnectionMessage({
    event: {
      event_id: "evt-ms-1",
      tenant_key: "tenant-key-1",
      sender: { sender_id: { open_id: "user-1" } },
      message: {
        message_id: "message-ms-1",
        chat_id: "chat-1",
        chat_type: "p2p",
        message_type: "text",
        content: JSON.stringify({ text: "already milliseconds" }),
        create_time: "1797568396360",
      },
    },
    botOpenId: "bot-1",
    keywords: [],
  });
  assertEquals(result.kind, "trigger");
  if (result.kind === "trigger") {
    assertEquals(result.message.occurredAtUnixMs, 1797568396360);
  }
});

Deno.test("long connection rejects malformed event metadata", () => {
  assertEquals(
    normalizeFeishuLongConnectionMessage({
      event: { message: {} },
      botOpenId: "bot-1",
      keywords: [],
    }),
    { kind: "reject", code: "invalid_envelope" },
  );
});

Deno.test("card actions normalize signed card fields for webhook and long connection", () => {
  const event = {
    context: { open_message_id: "om_card", open_chat_id: "oc_chat" },
    operator: { open_id: "ou_user" },
    action: {
      tag: "button",
      name: "approve",
      value: {
        lantai_action_token: "v1.payload.signature",
        lantai_run_id: "123e4567-e89b-12d3-a456-426614174000",
        lantai_signal_name: "human_task.completed",
        lantai_signal_dedup_key: "123e4567-e89b-12d3-a456-426614174001",
      },
    },
  };
  const normalized = normalizeFeishuCardAction({
    event,
    createTime: "1760000000",
  });
  assertEquals(normalized, {
    kind: "card_action",
    senderOpenId: "ou_user",
    messageId: "om_card",
    conversationId: "oc_chat",
    occurredAtUnixMs: 1760000000000,
    actionKey: "approve",
    valueJson: "{}",
    signalName: "human_task.completed",
    signalDedupKey: "123e4567-e89b-12d3-a456-426614174001",
    runId: "123e4567-e89b-12d3-a456-426614174000",
    actionToken: "v1.payload.signature",
  });
  const long = normalizeFeishuLongConnectionEvent({
    event: {
      ...event,
      event_id: "evt-card",
      tenant_key: "tenant-key-1",
      create_time: "1760000000",
    },
    botOpenId: "bot-1",
    keywords: [],
  });
  assertEquals(long.kind, "trigger");
  if (long.kind === "trigger" && "event" in long) {
    assertEquals(long.event.kind, "card_action");
  }
});

Deno.test("long connection propagates persistence errors for platform retry", async () => {
  const failure = new Error("gateway unavailable");
  let reported: Error | undefined;
  try {
    await deliverFeishuLongConnectionEvent({
      event: { kind: "reject", code: "invalid_envelope" },
      onEvent: () => Promise.reject(failure),
      onError: (error) => {
        reported = error;
      },
    });
    throw new Error("expected delivery to fail");
  } catch (error) {
    assertEquals(error, failure);
  }
  assertEquals(reported, failure);
});

Deno.test("plaintext challenge returns directly", async () => {
  const result = await parseFeishuWebhook({
    body: jsonBytes({
      type: "url_verification",
      token,
      challenge: "challenge-1",
    }),
    headers: {},
    verificationToken: token,
    encryptKey,
  });
  assertEquals(result, { kind: "challenge", challenge: "challenge-1" });
});
Deno.test("encrypted challenge decrypts without event signature", async () => {
  const body = await encryptedBody({
    type: "url_verification",
    token,
    challenge: "encrypted-challenge",
  });
  const result = await parseFeishuWebhook({
    body,
    headers: {},
    verificationToken: token,
    encryptKey,
  });
  assertEquals(result, { kind: "challenge", challenge: "encrypted-challenge" });
});
Deno.test("encrypted framing uses its byte length, independent of brace bytes", async () => {
  const body = await encryptedBody({
    type: "url_verification",
    token,
    challenge: "framed-challenge",
  }, new Uint8Array([0x7b, 0x7d, 0x7b, 0x7d, ...new Uint8Array(12)]));
  const result = await parseFeishuWebhook({
    body,
    headers: {},
    verificationToken: token,
    encryptKey,
  });
  assertEquals(result, { kind: "challenge", challenge: "framed-challenge" });
});
Deno.test("signed encrypted event verifies and returns event envelope", async () => {
  const event = { message: { text: "hello" } };
  const body = await encryptedBody({
    header: {
      event_id: "event-1",
      event_type: "im.message.receive_v1",
      create_time: "1710000000",
      tenant_key: "tenant-key",
      token,
      app_id: "cli_test",
    },
    event,
  });
  const timestamp = "1710000000";
  const nonce = "nonce";
  const signature = await sign(timestamp, nonce, body);
  const result = await parseFeishuWebhook({
    body,
    headers: {
      "X-Lark-Request-Timestamp": timestamp,
      "X-Lark-Request-Nonce": nonce,
      "X-Lark-Signature": signature,
    },
    verificationToken: token,
    encryptKey,
  });
  assertEquals(result, {
    kind: "event",
    eventId: "event-1",
    eventType: "im.message.receive_v1",
    tenantKey: "tenant-key",
    appId: "cli_test",
    createTime: "1710000000",
    event,
  });
  const bad = await parseFeishuWebhook({
    body,
    headers: {
      "X-Lark-Request-Timestamp": timestamp,
      "X-Lark-Request-Nonce": nonce,
      "X-Lark-Signature": "0".repeat(64),
    },
    verificationToken: token,
    encryptKey,
  });
  assertEquals(bad, { kind: "reject", status: 401, code: "invalid_signature" });
});
Deno.test("bad token, malformed and oversized inputs are rejected", async () => {
  assertEquals(
    await parseFeishuWebhook({
      body: jsonBytes({
        type: "url_verification",
        token: "wrong",
        challenge: "c",
      }),
      headers: {},
      verificationToken: token,
    }),
    { kind: "reject", status: 401, code: "invalid_token" },
  );
  assertEquals(
    await parseFeishuWebhook({
      body: new TextEncoder().encode("{"),
      headers: {},
      verificationToken: token,
    }),
    { kind: "reject", status: 400, code: "invalid_json" },
  );
  assertEquals(
    await parseFeishuWebhook({
      body: new Uint8Array(5),
      headers: {},
      verificationToken: token,
      maxBodyBytes: 4,
    }),
    { kind: "reject", status: 413, code: "body_too_large" },
  );
  assertEquals(
    await parseFeishuWebhook({
      body: jsonBytes({ type: "url_verification", token, challenge: "c" }),
      headers: {},
      verificationToken: token,
      encryptKey: "",
    }),
    { kind: "reject", status: 401, code: "invalid_configuration" },
  );
});

Deno.test("message events normalize text, bot mentions, chat kind, and file keys", () => {
  const text = normalizeFeishuMessage({
    event: {
      sender: { sender_id: { open_id: "ou_sender" } },
      message: {
        message_id: "om_text",
        chat_id: "oc_group",
        chat_type: "group",
        message_type: "text",
        content: JSON.stringify({ text: "Please review this" }),
        mentions: [{ id: { open_id: "ou_bot" } }],
      },
    },
    createTime: "1710000000",
    botOpenId: "ou_bot",
  });
  assertEquals(text, {
    kind: "message",
    senderOpenId: "ou_sender",
    conversationId: "oc_group",
    conversationKind: "group",
    messageId: "om_text",
    occurredAtUnixMs: 1710000000000,
    text: "Please review this",
    mentionsBot: true,
    fileKey: null,
  });
  const file = normalizeFeishuMessage({
    event: {
      sender: { sender_id: { open_id: "ou_sender" } },
      message: {
        message_id: "om_file",
        chat_id: "oc_direct",
        chat_type: "p2p",
        message_type: "file",
        content: JSON.stringify({ file_key: "file-key" }),
      },
    },
    createTime: "1710000001",
    botOpenId: "ou_bot",
  });
  assertEquals(file, {
    kind: "message",
    senderOpenId: "ou_sender",
    conversationId: "oc_direct",
    conversationKind: "direct",
    messageId: "om_file",
    occurredAtUnixMs: 1710000001000,
    text: "",
    mentionsBot: false,
    fileKey: "file-key",
  });
});

Deno.test("message normalization rejects malformed bodies and timestamps", () => {
  assertEquals(
    normalizeFeishuMessage({
      event: {},
      createTime: "1710000000",
      botOpenId: "",
    }),
    { kind: "reject", code: "invalid_message" },
  );
  assertEquals(
    normalizeFeishuMessage({
      event: {
        sender: { sender_id: { open_id: "u" } },
        message: {
          message_id: "m",
          chat_id: "c",
          chat_type: "p2p",
          message_type: "text",
          content: "bad",
        },
      },
      createTime: "bad",
      botOpenId: "",
    }),
    { kind: "reject", code: "invalid_timestamp" },
  );
  assertEquals(
    normalizeFeishuMessage({
      event: {
        sender: { sender_id: { open_id: "u" } },
        message: {
          message_id: "m",
          chat_id: "c",
          chat_type: "p2p",
          message_type: "unsupported",
          content: "{}",
        },
      },
      createTime: "1710000000",
      botOpenId: "",
    }),
    { kind: "reject", code: "unsupported_message_type" },
  );
});

Deno.test("group messages trigger only for bot mentions or configured keywords", () => {
  const normalized = normalizeFeishuMessage({
    event: {
      sender: { sender_id: { open_id: "ou_sender" } },
      message: {
        message_id: "om_group",
        chat_id: "oc_group",
        chat_type: "group",
        message_type: "text",
        content: JSON.stringify({ text: "Please review this contract" }),
      },
    },
    createTime: "1710000000",
    botOpenId: "ou_bot",
  });
  assertEquals(normalized.kind, "message");
  if (normalized.kind !== "message") return;

  assertEquals(
    decideFeishuMessageTrigger({ message: normalized, keywords: [] }),
    { kind: "ignore", reason: "group_not_addressed" },
  );
  assertEquals(
    decideFeishuMessageTrigger({
      message: { ...normalized, mentionsBot: true },
      keywords: [],
    }).kind,
    "trigger",
  );
  assertEquals(
    decideFeishuMessageTrigger({
      message: normalized,
      keywords: ["  CONTRACT  "],
    }).kind,
    "trigger",
  );
  assertEquals(
    decideFeishuMessageTrigger({
      message: { ...normalized, conversationKind: "direct" },
      keywords: [],
    }).kind,
    "trigger",
  );
});

async function encryptedBody(
  value: unknown,
  randomPrefix = new TextEncoder().encode("random-prefix-01"),
): Promise<Uint8Array> {
  if (randomPrefix.byteLength !== 16) {
    throw new Error("test random prefix must be 16 bytes");
  }
  const message = jsonBytes(value);
  const framed = new Uint8Array(20 + message.byteLength);
  framed.set(randomPrefix, 0);
  new DataView(framed.buffer).setUint32(16, message.byteLength, false);
  framed.set(message, 20);
  const iv = new TextEncoder().encode("1234567890abcdef");
  const keyBytes = await crypto.subtle.digest(
    "SHA-256",
    new TextEncoder().encode(encryptKey),
  );
  const key = await crypto.subtle.importKey("raw", keyBytes, "AES-CBC", false, [
    "encrypt",
  ]);
  const ciphertext = new Uint8Array(
    await crypto.subtle.encrypt({ name: "AES-CBC", iv }, key, framed),
  );
  const payload = new Uint8Array(iv.byteLength + ciphertext.byteLength);
  payload.set(iv);
  payload.set(ciphertext, iv.byteLength);
  return jsonBytes({ encrypt: btoa(String.fromCharCode(...payload)) });
}
async function sign(
  timestamp: string,
  nonce: string,
  body: Uint8Array,
): Promise<string> {
  const prefix = new TextEncoder().encode(timestamp + nonce + encryptKey);
  const value = new Uint8Array(prefix.byteLength + body.byteLength);
  value.set(prefix);
  value.set(body, prefix.byteLength);
  const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", value));
  return [...digest].map((byte) => byte.toString(16).padStart(2, "0")).join("");
}
function jsonBytes(value: unknown): Uint8Array {
  return new TextEncoder().encode(JSON.stringify(value));
}
function assertEquals(actual: unknown, expected: unknown): void {
  if (JSON.stringify(actual) !== JSON.stringify(expected)) {
    throw new Error(
      "Expected " + JSON.stringify(expected) + ", got " +
        JSON.stringify(actual),
    );
  }
}
