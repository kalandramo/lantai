import { parseFeishuIngressBinding, toChannelEvent } from "./ingress.ts";
import { normalizeFeishuLongConnectionMessage } from "./long_connection.ts";

const bindingInput = {
  tenantId: "123e4567-e89b-12d3-a456-426614174000",
  workspaceId: "123e4567-e89b-12d3-a456-426614174001",
  tenantKey: "feishu-tenant-1",
  appId: "cli_0123456789abcdef",
  hmacKey: "0123456789abcdef0123456789abcdef",
  target: "127.0.0.1:9092",
};

Deno.test("Feishu ingress binding validates tenant scope and secret strength", () => {
  const binding = parseFeishuIngressBinding(bindingInput);
  assertEquals(binding.tenantId, bindingInput.tenantId);
  assertThrows(() =>
    parseFeishuIngressBinding({
      ...bindingInput,
      target: "0.0.0.0:9092",
    })
  );
  assertThrows(() =>
    parseFeishuIngressBinding({
      ...bindingInput,
      hmacKey: "short",
    })
  );
});

Deno.test("Feishu ingress maps a normalized message into channel contract", async () => {
  const binding = parseFeishuIngressBinding(bindingInput);
  const normalized = normalizeFeishuLongConnectionMessage({
    event: {
      event_id: "evt-123",
      tenant_key: binding.tenantKey,
      app_id: binding.appId,
      sender: { sender_id: { open_id: "ou_user_1" } },
      message: {
        message_id: "om_message_1",
        chat_id: "oc_chat_1",
        chat_type: "group",
        message_type: "text",
        content: JSON.stringify({ text: "please review this" }),
        create_time: "1760000000",
        mentions: [],
      },
    },
    botOpenId: "ou_bot",
    keywords: ["review"],
  });
  if (normalized.kind !== "trigger") {
    throw new Error("expected Feishu event to become a trigger");
  }

  const event = await toChannelEvent(binding, normalized);
  assertEquals(event.channel, "feishu");
  assertEquals(event.external_event_id, "evt-123");
  assertEquals(event.tenant_id, binding.tenantId);
  assertEquals(event.workspace_id, binding.workspaceId);
  assertEquals(event.occurred_at_unix_ms, "1760000000000");
  assertEquals(event.sender?.external_user_id, "ou_user_1");
  assertEquals(event.sender?.mapped, false);
  assertEquals(event.message?.message_id, "om_message_1");
  assertEquals(
    event.event_id,
    await toChannelEvent(binding, normalized).then((retry) => retry.event_id),
  );
});

Deno.test("Feishu ingress rejects events outside its configured app or tenant", async () => {
  const binding = parseFeishuIngressBinding(bindingInput);
  const normalized = normalizeFeishuLongConnectionMessage({
    event: {
      event_id: "evt-123",
      tenant_key: "another-tenant",
      app_id: binding.appId,
      sender: { sender_id: { open_id: "ou_user_1" } },
      message: {
        message_id: "om_message_1",
        chat_id: "oc_chat_1",
        chat_type: "group",
        message_type: "text",
        content: JSON.stringify({ text: "please review this" }),
        create_time: "1760000000",
        mentions: [],
      },
    },
    botOpenId: "ou_bot",
    keywords: ["review"],
  });
  if (normalized.kind !== "trigger") {
    throw new Error("expected Feishu event to become a trigger");
  }
  await assertRejects(() => toChannelEvent(binding, normalized));
});

function assertEquals(actual: unknown, expected: unknown): void {
  if (JSON.stringify(actual) !== JSON.stringify(expected)) {
    throw new Error(
      "Expected " + JSON.stringify(expected) + ", got " +
        JSON.stringify(actual),
    );
  }
}

function assertThrows(callback: () => unknown): void {
  try {
    callback();
  } catch {
    return;
  }
  throw new Error("expected callback to throw");
}

async function assertRejects(callback: () => Promise<unknown>): Promise<void> {
  try {
    await callback();
  } catch {
    return;
  }
  throw new Error("expected promise to reject");
}
