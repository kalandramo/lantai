import {
  createFeishuWebhookHandler,
  type FeishuWebhookHostOptions,
} from "./webhook_host.ts";
import {
  type FeishuIngressClient,
  parseFeishuIngressBinding,
} from "./ingress.ts";

const token = "verification-token";
const binding = parseFeishuIngressBinding({
  tenantId: "123e4567-e89b-12d3-a456-426614174000",
  workspaceId: "123e4567-e89b-12d3-a456-426614174001",
  tenantKey: "tenant-key",
  appId: "cli_0123456789abcdef",
  hmacKey: "0123456789abcdef0123456789abcdef",
  target: "127.0.0.1:9092",
});

function options(accepted: unknown[] = []): FeishuWebhookHostOptions {
  const ingress: FeishuIngressClient = {
    accept: (event) => {
      accepted.push(event);
      return Promise.resolve();
    },
    close: () => {},
  };
  return {
    binding,
    botOpenId: "ou_bot",
    verificationToken: token,
    keywords: [],
    ingress,
    onError: () => {},
  };
}

Deno.test("webhook host handles challenge and rejects invalid requests", async () => {
  const handler = createFeishuWebhookHandler(options());
  const challenge = await handler(
    new Request("http://gateway/channels/feishu/events", {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({
        type: "url_verification",
        token,
        challenge: "abc",
      }),
    }),
  );
  assertEquals(challenge.status, 200);
  assertEquals(await challenge.json(), { challenge: "abc" });
  const missing = await handler(
    new Request("http://gateway/channels/feishu/events", { method: "GET" }),
  );
  assertEquals(missing.status, 405);
  const wrongPath = await handler(
    new Request("http://gateway/other", { method: "POST" }),
  );
  assertEquals(wrongPath.status, 404);
});

Deno.test("webhook host persists normalized trigger events before acknowledging", async () => {
  const accepted: unknown[] = [];
  const handler = createFeishuWebhookHandler(options(accepted));
  const body = {
    schema: "2.0",
    header: {
      event_id: "event-1",
      event_type: "im.message.receive_v1",
      tenant_key: binding.tenantKey,
      token,
      app_id: binding.appId,
      create_time: "1710000000",
    },
    event: {
      sender: { sender_id: { open_id: "ou_user" } },
      message: {
        message_id: "om_1",
        chat_id: "oc_1",
        chat_type: "p2p",
        message_type: "text",
        content: JSON.stringify({ text: "hello" }),
      },
    },
  };
  const response = await handler(
    new Request("http://gateway/channels/feishu/events", {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(body),
    }),
  );
  assertEquals(response.status, 200);
  assertEquals(accepted.length, 1);
  const event = accepted[0] as {
    message?: { message_id?: string };
    sender?: { external_user_id?: string };
  };
  assertEquals(event.message?.message_id, "om_1");
  assertEquals(event.sender?.external_user_id, "ou_user");
});

Deno.test("webhook host retries on persistence failure and rejects oversized payloads", async () => {
  const failed = options();
  failed.ingress.accept = () =>
    Promise.reject(new Error("database unavailable"));
  const handler = createFeishuWebhookHandler(failed);
  const body = {
    header: {
      event_id: "event-2",
      event_type: "im.message.receive_v1",
      tenant_key: binding.tenantKey,
      token,
      create_time: "1710000000",
    },
    event: {
      sender: { sender_id: { open_id: "ou_user" } },
      message: {
        message_id: "om_2",
        chat_id: "oc_1",
        chat_type: "p2p",
        message_type: "text",
        content: JSON.stringify({ text: "hello" }),
      },
    },
  };
  const retry = await handler(
    new Request("http://gateway/channels/feishu/events", {
      method: "POST",
      body: JSON.stringify(body),
    }),
  );
  assertEquals(retry.status, 503);
  const oversized = await handler(
    new Request("http://gateway/channels/feishu/events", {
      method: "POST",
      body: "x".repeat((1 << 20) + 1),
    }),
  );
  assertEquals(oversized.status, 413);
});

Deno.test("webhook host forwards card action callbacks to durable ingress", async () => {
  const accepted: unknown[] = [];
  const handler = createFeishuWebhookHandler(options(accepted));
  const response = await handler(
    new Request("http://gateway/channels/feishu/events", {
      method: "POST",
      body: JSON.stringify({
        header: {
          event_id: "card-event-1",
          event_type: "card.action.trigger",
          tenant_key: binding.tenantKey,
          token,
          app_id: binding.appId,
          create_time: "1760000000",
        },
        event: {
          context: { open_message_id: "om_card", open_chat_id: "oc_card" },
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
        },
      }),
    }),
  );
  assertEquals(response.status, 200);
  assertEquals(accepted.length, 1);
  const event = accepted[0] as {
    card_action?: { action_key?: string; run_id?: string };
  };
  assertEquals(event.card_action?.action_key, "approve");
  assertEquals(
    event.card_action?.run_id,
    "123e4567-e89b-12d3-a456-426614174000",
  );
});

function assertEquals(actual: unknown, expected: unknown): void {
  if (JSON.stringify(actual) !== JSON.stringify(expected)) {
    throw new Error(
      "Expected " + JSON.stringify(expected) + ", got " +
        JSON.stringify(actual),
    );
  }
}
