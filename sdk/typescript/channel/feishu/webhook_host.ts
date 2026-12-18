import {
  type FeishuIngressBinding,
  type FeishuIngressClient,
  type FeishuDownloadSource,
  toChannelEvent,
} from "./ingress.ts";
import {
  decideFeishuMessageTrigger,
  normalizeFeishuCardAction,
  normalizeFeishuMessage,
  parseFeishuWebhook,
} from "./webhook.ts";

const webhookPath = "/channels/feishu/events";
const maxBodyBytes = 1 << 20;

export type FeishuWebhookHostOptions = {
  binding: FeishuIngressBinding;
  botOpenId: string;
  verificationToken: string;
  encryptKey?: string;
  keywords: readonly string[];
  ingress: FeishuIngressClient;
  onError(error: Error): void;
};

export function createFeishuWebhookHandler(
  options: FeishuWebhookHostOptions,
): (request: Request) => Promise<Response> {
  return async (request) => {
    const url = new URL(request.url);
    if (url.pathname !== webhookPath) {
      return new Response("not found", { status: 404 });
    }
    if (request.method !== "POST") {
      return new Response("method not allowed", {
        status: 405,
        headers: { allow: "POST" },
      });
    }

    const body = await readBoundedBody(request, maxBodyBytes);
    if (body.kind === "too_large") {
      return jsonResponse(413, { code: "body_too_large" });
    }
    if (body.kind === "invalid_length") {
      return jsonResponse(400, { code: "invalid_content_length" });
    }

    try {
      const parsed = await parseFeishuWebhook({
        body: body.bytes,
        headers: Object.fromEntries(request.headers.entries()),
        verificationToken: options.verificationToken,
        ...(options.encryptKey === undefined
          ? {}
          : { encryptKey: options.encryptKey }),
        maxBodyBytes,
      });
      if (parsed.kind === "reject") {
        return jsonResponse(parsed.status, { code: parsed.code });
      }
      if (parsed.kind === "challenge") {
        return jsonResponse(200, { challenge: parsed.challenge });
      }
      if (parsed.eventType === "url_verification") {
        const challenge = parsed.event["challenge"];
        if (typeof challenge !== "string" || challenge.length === 0) {
          return jsonResponse(400, { code: "invalid_challenge" });
        }
        return jsonResponse(200, { challenge });
      }
      if (
        parsed.eventType !== "im.message.receive_v1" &&
        parsed.eventType !== "card.action.trigger"
      ) {
        return acceptedResponse();
      }
      if (parsed.tenantKey !== options.binding.tenantKey) {
        return jsonResponse(401, { code: "tenant_mismatch" });
      }
      if (
        parsed.appId !== undefined && parsed.appId !== options.binding.appId
      ) {
        return jsonResponse(401, { code: "app_mismatch" });
      }

      const normalized = parsed.eventType === "card.action.trigger"
        ? normalizeFeishuCardAction({
          event: parsed.event,
          createTime: parsed.createTime,
        })
        : normalizeFeishuMessage({
          event: parsed.event,
          createTime: parsed.createTime,
          botOpenId: options.botOpenId,
        });
      if (normalized.kind === "reject") {
        options.onError(
          new Error(`Feishu message rejected: ${normalized.code}`),
        );
        return acceptedResponse();
      }
      if (normalized.kind === "card_action") {
        await options.ingress.accept(
          await toChannelEvent(options.binding, {
            kind: "trigger",
            externalEventId: parsed.eventId,
            tenantKey: parsed.tenantKey,
            appId: parsed.appId,
            event: normalized,
          }),
        );
        return acceptedResponse();
      }
      const decision = decideFeishuMessageTrigger({
        message: normalized,
        keywords: options.keywords,
      });
      if (decision.kind === "ignore") return acceptedResponse();

      const event = await toChannelEvent(options.binding, {
        kind: "trigger",
        externalEventId: parsed.eventId,
        tenantKey: parsed.tenantKey,
        appId: parsed.appId,
        message: decision.message,
      });
      const files: FeishuDownloadSource[] = decision.message.fileKey === null
        ? []
        : [{ fileKey: decision.message.fileKey }];
      await options.ingress.accept(event, files);
      return acceptedResponse();
    } catch (cause) {
      const error = cause instanceof Error
        ? cause
        : new Error("Feishu webhook processing failed");
      options.onError(error);
      return jsonResponse(503, { code: "temporarily_unavailable" });
    }
  };
}

export function startFeishuWebhookServer(input: {
  options: FeishuWebhookHostOptions;
  signal: AbortSignal;
}): Deno.HttpServer<Deno.NetAddr> {
  return Deno.serve({
    hostname: "127.0.0.1",
    port: 0,
    signal: input.signal,
  }, createFeishuWebhookHandler(input.options));
}

type BoundedBody =
  | { kind: "ok"; bytes: Uint8Array }
  | { kind: "too_large" }
  | { kind: "invalid_length" };

async function readBoundedBody(
  request: Request,
  limit: number,
): Promise<BoundedBody> {
  const contentLength = request.headers.get("content-length");
  if (contentLength !== null) {
    const parsed = Number(contentLength);
    if (!Number.isSafeInteger(parsed) || parsed < 0) {
      return { kind: "invalid_length" };
    }
    if (parsed > limit) return { kind: "too_large" };
  }
  if (request.body === null) return { kind: "ok", bytes: new Uint8Array() };

  const reader = request.body.getReader();
  const chunks: Uint8Array[] = [];
  let size = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      size += value.byteLength;
      if (size > limit) {
        await reader.cancel();
        return { kind: "too_large" };
      }
      chunks.push(value);
    }
  } finally {
    reader.releaseLock();
  }
  const bytes = new Uint8Array(size);
  let offset = 0;
  for (const chunk of chunks) {
    bytes.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return { kind: "ok", bytes };
}

function acceptedResponse(): Response {
  return jsonResponse(200, { code: 0 });
}

function jsonResponse(status: number, value: unknown): Response {
  return new Response(JSON.stringify(value), {
    status,
    headers: { "content-type": "application/json; charset=utf-8" },
  });
}
