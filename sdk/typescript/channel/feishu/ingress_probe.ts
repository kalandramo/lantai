import {
  newFeishuIngressClient,
  parseFeishuIngressBinding,
} from "./ingress.ts";

function requiredEnv(name: string): string {
  const value = Deno.env.get(name);
  if (!value) throw new Error(name + " is required");
  return value;
}

export async function sendIngressProbe(): Promise<void> {
  const binding = parseFeishuIngressBinding({
    tenantId: "123e4567-e89b-12d3-a456-426614174000",
    workspaceId: "123e4567-e89b-12d3-a456-426614174001",
    tenantKey: "tenant-key",
    appId: "cli_0123456789abcdef",
    hmacKey: requiredEnv("LANTAI_TEST_FEISHU_HMAC_KEY"),
    target: requiredEnv("LANTAI_TEST_FEISHU_TARGET"),
  });
  const client = newFeishuIngressClient(binding);
  try {
    await client.accept({
      event_id: "123e4567-e89b-12d3-a456-426614174002",
      channel: "feishu",
      external_event_id: "event-123",
      tenant_id: binding.tenantId,
      workspace_id: binding.workspaceId,
      occurred_at_unix_ms: "1760000000000",
      sender: {
        external_user_id: "ou_user",
        principal_id: "",
        mapped: false,
      },
      message: {
        conversation_id: "oc_chat",
        conversation_kind: "group",
        message_id: "om_message",
        text: "please review",
        mentions_bot: true,
        has_file: false,
        files: [],
      },
    });
  } finally {
    client.close();
  }
}

if (import.meta.main) await sendIngressProbe();
