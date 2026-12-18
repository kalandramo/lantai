import {
  newFeishuIngressClient,
  parseFeishuIngressBinding,
  toChannelEvent,
  type FeishuDownloadSource,
} from "./ingress.ts";
import { startFeishuLongConnection } from "./long_connection.ts";
import { startFeishuWebhookServer } from "./webhook_host.ts";
import { startFeishuResourceServer } from "./resource_server.ts";

type FeishuTransport = "long_connection" | "webhook";

function requiredEnv(name: string): string {
  const value = Deno.env.get(name)?.trim();
  if (!value) throw new Error(`${name} is required`);
  return value;
}

function readyLine(transport: FeishuTransport, address?: string, resourceAddress?: string): string {
  return JSON.stringify({
    component: "feishu-ingress",
    status: "ready",
    transport,
    ...(address === undefined ? {} : { address }),
    ...(resourceAddress === undefined ? {} : { resource_address: resourceAddress }),
  });
}

async function writeReady(line: string): Promise<void> {
  await Deno.stdout.write(new TextEncoder().encode(line + "\n"));
}

export async function runFeishuAdapter(): Promise<void> {
  const transport = Deno.env.get("LANTAI_FEISHU_TRANSPORT");
  if (transport !== "long_connection" && transport !== "webhook") {
    throw new Error(
      "LANTAI_FEISHU_TRANSPORT must be webhook or long_connection",
    );
  }

  const binding = parseFeishuIngressBinding({
    tenantId: requiredEnv("LANTAI_TENANT_ID"),
    workspaceId: requiredEnv("LANTAI_WORKSPACE_ID"),
    tenantKey: requiredEnv("LANTAI_FEISHU_TENANT_KEY"),
    appId: requiredEnv("LANTAI_FEISHU_APP_ID"),
    hmacKey: requiredEnv("LANTAI_INTERNAL_RPC_HMAC_KEY"),
    target: Deno.env.get("LANTAI_CHANNEL_GATEWAY_ADDR")?.trim() ||
      "127.0.0.1:9092",
  });
  const botOpenId = requiredEnv("LANTAI_FEISHU_BOT_OPEN_ID");
  const keywords = (Deno.env.get("LANTAI_FEISHU_TRIGGER_KEYWORDS") ?? "")
    .split(",")
    .map((keyword) => keyword.trim())
    .filter(Boolean);
  const ingress = newFeishuIngressClient(binding);
  const resourceToken = binding.hmacKey;
  const resourceServer = startFeishuResourceServer({
    appId: binding.appId,
    appSecret: requiredEnv("LANTAI_FEISHU_APP_SECRET"),
    token: resourceToken,
    address: Deno.env.get("LANTAI_FEISHU_RESOURCE_ADDR")?.trim() || "127.0.0.1:9093",
  });
  const resourceAddress = `${resourceServer.addr.hostname}:${resourceServer.addr.port}`;
  const controller = new AbortController();
  let removeSignalHandlers = () => {};
  const shutdown = new Promise<void>((resolve) => {
    const stop = () => {
      removeSignalHandlers();
      controller.abort();
      resolve();
    };
    Deno.addSignalListener("SIGINT", stop);
    Deno.addSignalListener("SIGTERM", stop);
    removeSignalHandlers = () => {
      Deno.removeSignalListener("SIGINT", stop);
      Deno.removeSignalListener("SIGTERM", stop);
    };
  });
  const onError = (error: Error) => {
    console.error(JSON.stringify({
      component: "feishu-ingress",
      status: "error",
      message: error.message,
    }));
  };

  try {
    if (transport === "long_connection") {
      const connection = await startFeishuLongConnection({
        appId: binding.appId,
        appSecret: requiredEnv("LANTAI_FEISHU_APP_SECRET"),
        botOpenId,
        keywords,
        signal: controller.signal,
        onEvent: async (event) => {
          if (event.kind === "ignore") return;
          if (event.kind === "reject") {
            onError(new Error(`Feishu event rejected: ${event.code}`));
            return;
          }
          const channelEvent = await toChannelEvent(binding, event);
          const files: FeishuDownloadSource[] = "message" in event && event.message.fileKey !== null
            ? [{ fileKey: event.message.fileKey }]
            : [];
          await ingress.accept(channelEvent, files);
        },
        onError,
      });
      try {
        await writeReady(readyLine(transport, undefined, resourceAddress));
        await shutdown;
      } finally {
        connection.close();
      }
      return;
    }

    const server = startFeishuWebhookServer({
      options: {
        binding,
        botOpenId,
        verificationToken: requiredEnv("LANTAI_FEISHU_VERIFICATION_TOKEN"),
        ...(Deno.env.get("LANTAI_FEISHU_ENCRYPT_KEY") === undefined
          ? {}
          : { encryptKey: Deno.env.get("LANTAI_FEISHU_ENCRYPT_KEY")! }),
        keywords,
        ingress,
        onError,
      },
      signal: controller.signal,
    });
    const address = `${server.addr.hostname}:${server.addr.port}`;
    await writeReady(readyLine(transport, address, resourceAddress));
    await Promise.race([server.finished, shutdown]);
  } finally {
    removeSignalHandlers();
    controller.abort();
    ingress.close();
    await resourceServer.shutdown();
  }
}

if (import.meta.main) {
  await runFeishuAdapter();
}
