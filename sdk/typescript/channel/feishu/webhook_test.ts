import { normalizeFeishuMessage, parseFeishuWebhook } from "./webhook.ts";
const token = "verification-token";
const encryptKey = "0123456789abcdef0123456789abcdef";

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
