import type * as Lark from "@larksuiteoapi/node-sdk";
import { z } from "zod";
import {
  decideFeishuMessageTrigger,
  type FeishuTriggerDecision,
  type MessageNormalization,
  type NormalizedFeishuCardAction,
  type NormalizedFeishuMessage,
  normalizeFeishuCardAction,
  normalizeFeishuMessage,
} from "./webhook.ts";

const LongConnectionEnvelopeSchema = z.object({
  event_id: z.string().min(1),
  tenant_key: z.string().min(1),
  app_id: z.string().min(1).optional(),
  create_time: z.string().min(1).optional(),
  action_time: z.union([z.string().min(1), z.number().finite()]).optional(),
  message: z.object({ create_time: z.string().min(1) }).passthrough()
    .optional(),
}).passthrough();

export type FeishuLongConnectionEvent =
  | {
    kind: "trigger";
    externalEventId: string;
    tenantKey: string;
    appId: string | undefined;
    message: NormalizedFeishuMessage;
  }
  | {
    kind: "trigger";
    externalEventId: string;
    tenantKey: string;
    appId: string | undefined;
    event: NormalizedFeishuCardAction;
  }
  | Extract<FeishuTriggerDecision, { kind: "ignore" }>
  | { kind: "reject"; code: string };
type FeishuLongConnectionMessageResult =
  | {
    kind: "trigger";
    externalEventId: string;
    tenantKey: string;
    appId: string | undefined;
    message: NormalizedFeishuMessage;
  }
  | Extract<FeishuTriggerDecision, { kind: "ignore" }>
  | { kind: "reject"; code: string };

export type FeishuLongConnectionOptions = {
  appId: string;
  appSecret: string;
  botOpenId: string;
  keywords: readonly string[];
  signal: AbortSignal;
  onEvent(event: FeishuLongConnectionEvent): Promise<void>;
  onError(error: Error): void;
};

export type FeishuLongConnection = {
  close(): void;
  status(): ReturnType<Lark.WSClient["getConnectionStatus"]>;
};

const startupTimeoutMs = 20_000;

export function normalizeFeishuLongConnectionMessage(input: {
  event: unknown;
  botOpenId: string;
  keywords: readonly string[];
}): FeishuLongConnectionMessageResult {
  const envelope = LongConnectionEnvelopeSchema.safeParse(input.event);
  if (!envelope.success) {
    return { kind: "reject", code: "invalid_envelope" };
  }
  const envelopeMessage = envelope.data.message;
  if (envelopeMessage === undefined) {
    return { kind: "reject", code: "invalid_envelope" };
  }
  const normalized: MessageNormalization = normalizeFeishuMessage({
    event: input.event,
    createTime: envelopeMessage.create_time,
    botOpenId: input.botOpenId,
  });
  if (normalized.kind === "reject") {
    return normalized;
  }
  const decision = decideFeishuMessageTrigger({
    message: normalized,
    keywords: input.keywords,
  });
  if (decision.kind === "ignore") return decision;
  return {
    kind: "trigger",
    externalEventId: envelope.data.event_id,
    tenantKey: envelope.data.tenant_key,
    appId: envelope.data.app_id,
    message: decision.message,
  };
}

export function normalizeFeishuLongConnectionEvent(input: {
  event: unknown;
  botOpenId: string;
  keywords: readonly string[];
}): FeishuLongConnectionEvent {
  const envelope = LongConnectionEnvelopeSchema.safeParse(input.event);
  if (!envelope.success) return { kind: "reject", code: "invalid_envelope" };
  if (envelope.data.message === undefined) {
    const card = normalizeFeishuCardAction({
      event: input.event,
      createTime: envelope.data.create_time ??
        String(envelope.data.action_time ?? ""),
    });
    if (card.kind === "reject") return card;
    return {
      kind: "trigger",
      externalEventId: envelope.data.event_id,
      tenantKey: envelope.data.tenant_key,
      appId: envelope.data.app_id,
      event: card,
    };
  }
  return normalizeFeishuLongConnectionMessage(input);
}

export async function deliverFeishuLongConnectionEvent(input: {
  event: FeishuLongConnectionEvent;
  onEvent(event: FeishuLongConnectionEvent): Promise<void>;
  onError(error: Error): void;
}): Promise<void> {
  try {
    await input.onEvent(input.event);
  } catch (cause) {
    const error = cause instanceof Error
      ? cause
      : new Error("event handler failed");
    input.onError(error);
    throw error;
  }
}

// startFeishuLongConnection waits until the first successful platform handshake.
// The caller owns the returned connection and must close it during shutdown.
export async function startFeishuLongConnection(
  options: FeishuLongConnectionOptions,
): Promise<FeishuLongConnection> {
  if (
    !options.appId.trim() || !options.appSecret.trim() ||
    !options.botOpenId.trim()
  ) {
    throw new Error(
      "Feishu long connection requires app credentials and bot open ID",
    );
  }
  if (options.signal.aborted) {
    throw new DOMException("connection startup cancelled", "AbortError");
  }
  const Lark = await import("@larksuiteoapi/node-sdk");

  let resolveReady!: () => void;
  let rejectReady!: (error: Error) => void;
  const ready = new Promise<void>((resolve, reject) => {
    resolveReady = resolve;
    rejectReady = reject;
  });
  const client = new Lark.WSClient({
    appId: options.appId,
    appSecret: options.appSecret,
    autoReconnect: true,
    handshakeTimeoutMs: 10_000,
    loggerLevel: Lark.LoggerLevel.warn,
    onReady: resolveReady,
    onError: (error) => {
      rejectReady(error);
      options.onError(error);
    },
  });
  const dispatcher = new Lark.EventDispatcher({
    loggerLevel: Lark.LoggerLevel.warn,
  }).register({
    "im.message.receive_v1": async (data) => {
      const event = normalizeFeishuLongConnectionEvent({
        event: data,
        botOpenId: options.botOpenId,
        keywords: options.keywords,
      });
      await deliverFeishuLongConnectionEvent({
        event,
        onEvent: options.onEvent,
        onError: options.onError,
      });
    },
    "card.action.trigger": async (data: unknown) => {
      const event = normalizeFeishuLongConnectionEvent({
        event: data,
        botOpenId: options.botOpenId,
        keywords: options.keywords,
      });
      await deliverFeishuLongConnectionEvent({
        event,
        onEvent: options.onEvent,
        onError: options.onError,
      });
    },
  });

  let closed = false;
  const close = () => {
    if (closed) return;
    closed = true;
    options.signal.removeEventListener("abort", abort);
    client.close({ force: true });
  };
  const abort = () => {
    close();
    rejectReady(new DOMException("connection startup cancelled", "AbortError"));
  };
  options.signal.addEventListener("abort", abort, { once: true });

  let timeoutHandle: ReturnType<typeof setTimeout> | undefined;
  const timeout = new Promise<never>((_resolve, reject) => {
    timeoutHandle = setTimeout(() => {
      reject(new Error("Feishu long connection startup timed out"));
    }, startupTimeoutMs);
  });
  try {
    const starting = client.start({ eventDispatcher: dispatcher });
    await Promise.race([ready, starting.then(() => ready), timeout]);
  } catch (error) {
    close();
    throw error instanceof Error
      ? error
      : new Error("Feishu long connection failed");
  } finally {
    if (timeoutHandle !== undefined) clearTimeout(timeoutHandle);
  }

  return {
    close,
    status: () => client.getConnectionStatus(),
  };
}
