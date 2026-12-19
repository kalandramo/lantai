import * as grpc from "@grpc/grpc-js";
import { loadSync } from "@grpc/proto-loader";
import { Buffer } from "node:buffer";
import { fileURLToPath } from "node:url";
import { z } from "zod";
import type { ChannelEvent } from "../../gen/events/v1/ChannelEvent.ts";
import type {
  AcceptChannelEventRequest,
} from "../../gen/platform/v1/AcceptChannelEventRequest.ts";
import type { FeishuLongConnectionEvent } from "./long_connection.ts";

const BindingSchema = z.strictObject({
  tenantId: z.string().uuid(),
  workspaceId: z.string().uuid(),
  tenantKey: z.string().min(1),
  appId: z.string().regex(/^cli_[0-9a-fA-F]{16}$/),
  hmacKey: z.string().min(32),
  target: z.string().regex(/^(localhost|127\.0\.0\.1|\[::1\]):[0-9]{1,5}$/),
});

export type FeishuIngressBinding = z.infer<typeof BindingSchema>;

export function parseFeishuIngressBinding(
  input: unknown,
): FeishuIngressBinding {
  const binding = BindingSchema.parse(input);
  if (new TextEncoder().encode(binding.hmacKey).byteLength < 32) {
    throw new Error("internal RPC HMAC key must contain at least 32 bytes");
  }
  return binding;
}

export async function toChannelEvent(
  binding: FeishuIngressBinding,
  input: Extract<FeishuLongConnectionEvent, { kind: "trigger" }>,
): Promise<ChannelEvent> {
  if (input.tenantKey !== binding.tenantKey) {
    throw new Error(
      "Feishu event tenant key does not match this adapter binding",
    );
  }
  if (input.appId !== undefined && input.appId !== binding.appId) {
    throw new Error("Feishu event app ID does not match this adapter binding");
  }
  const internalEventId = await uuidV5(
    "lantai:feishu:" + binding.tenantId + ":" + input.externalEventId,
  );
  if ("event" in input) {
    const card = input.event;
    return {
      event_id: internalEventId,
      channel: "feishu",
      external_event_id: input.externalEventId,
      tenant_id: binding.tenantId,
      workspace_id: binding.workspaceId,
      occurred_at_unix_ms: String(card.occurredAtUnixMs),
      sender: {
        external_user_id: card.senderOpenId,
        principal_id: "",
        mapped: false,
      },
      card_action: {
        message_id: card.messageId,
        action_key: card.actionKey,
        value_json: Buffer.from(card.valueJson, "utf8"),
        signal_name: card.signalName,
        signal_dedup_key: card.signalDedupKey,
        run_id: card.runId,
        action_token: Buffer.from(card.actionToken, "utf8"),
      },
    } satisfies ChannelEvent;
  }
  const message = input.message;
  return {
    event_id: internalEventId,
    channel: "feishu",
    external_event_id: input.externalEventId,
    tenant_id: binding.tenantId,
    workspace_id: binding.workspaceId,
    occurred_at_unix_ms: String(message.occurredAtUnixMs),
    sender: {
      external_user_id: message.senderOpenId,
      principal_id: "",
      mapped: false,
    },
    message: {
      conversation_id: message.conversationId,
      conversation_kind: message.conversationKind,
      message_id: message.messageId,
      text: message.text,
      mentions_bot: message.mentionsBot,
      has_file: false,
      files: [],
    },
  } satisfies ChannelEvent;
}

export type FeishuDownloadSource = {
  fileKey: string;
  filename?: string;
  mime?: string;
  expectedBytes?: number;
};

export type FeishuIngressClient = {
  accept(event: ChannelEvent, files?: readonly FeishuDownloadSource[]): Promise<void>;
  close(): void;
};

const acceptMethod = "/platform.v1.WorkflowTriggerService/AcceptChannelEvent";
const authMetadataKey = "lantai-internal-auth";
const authTTLMS = 20_000;
const rpcTimeoutMS = 2_000;

export function newFeishuIngressClient(
  binding: FeishuIngressBinding,
  now: () => number = Date.now,
): FeishuIngressClient {
  const protoPath = fileURLToPath(
    new URL("../../../../proto/platform/v1/trigger.proto", import.meta.url),
  );
  const packageDefinition = loadSync(protoPath, {
    keepCase: true,
    longs: String,
    enums: String,
    defaults: true,
    oneofs: true,
  });
  const loadedService = packageDefinition[
    "platform.v1.WorkflowTriggerService"
  ];
  if (loadedService === undefined || "format" in loadedService) {
    throw new Error("WorkflowTriggerService proto definition is missing");
  }
  const acceptChannelEvent = loadedService["AcceptChannelEvent"];
  if (
    acceptChannelEvent === undefined ||
    loadedService["TriggerChannelEvent"] === undefined
  ) {
    throw new Error("WorkflowTriggerService methods are missing");
  }
  const method = {
    requestSerialize: (request: AcceptChannelEventRequest) =>
      acceptChannelEvent.requestSerialize(request),
    responseDeserialize: (bytes: Buffer) =>
      acceptChannelEvent.responseDeserialize(bytes),
  };
  const client = new grpc.Client(
    binding.target,
    grpc.credentials.createInsecure(),
  );

  return {
    async accept(event, files = []) {
      const eventJson = files.length === 0
        ? JSON.stringify(event)
        : JSON.stringify({
          schema_version: 1,
          event,
          attachments: files.map((file, fileIndex) => ({
            file_index: fileIndex,
            file_key: file.fileKey,
            filename: file.filename ?? "",
            mime: file.mime ?? "",
            expected_bytes: file.expectedBytes ?? 0,
          })),
        });
      const request: AcceptChannelEventRequest = {
        tenant_id: binding.tenantId,
        event_json: Buffer.from(eventJson, "utf8"),
      };
      const signedAt = now();
      const deadline = signedAt + rpcTimeoutMS;
      const metadata = await signInternalRequest({
        binding,
        request,
        serialize: method.requestSerialize,
        now: signedAt,
      });
      await new Promise<void>((resolve, reject) => {
        client.makeUnaryRequest(
          acceptMethod,
          method.requestSerialize,
          method.responseDeserialize,
          request,
          metadata,
          { deadline: new Date(deadline) },
          (error, response) => {
            if (error !== null) {
              reject(error);
            } else if (response === undefined) {
              reject(new Error("channel ingress returned no response"));
            } else {
              resolve();
            }
          },
        );
      });
    },
    close() {
      client.close();
    },
  };
}

async function signInternalRequest(input: {
  binding: FeishuIngressBinding;
  request: AcceptChannelEventRequest;
  serialize(request: AcceptChannelEventRequest): Buffer;
  now: number;
}): Promise<grpc.Metadata> {
  const requestBytes = input.serialize(input.request);
  const methodBytes = new TextEncoder().encode(acceptMethod);
  const signedRequest = new Uint8Array(
    methodBytes.byteLength + requestBytes.byteLength,
  );
  signedRequest.set(methodBytes);
  signedRequest.set(requestBytes, methodBytes.byteLength);
  const requestDigest = await crypto.subtle.digest("SHA-256", signedRequest);
  const requestHash = [...new Uint8Array(requestDigest)]
    .map((byte) => byte.toString(16).padStart(2, "0"))
    .join("");
  const expiryNanos = BigInt(input.now + authTTLMS) * 1_000_000n;
  const executionContext = {
    TenantID: input.binding.tenantId,
    WorkspaceID: input.binding.workspaceId,
    Principal: { id: "feishu-adapter", kind: "service" },
    RunID: "",
    NodeID: "",
    Attempt: 0,
    TraceID: "feishu-ingress-" + requestHash.slice(0, 24),
    Budget: {
      remaining_tokens: 0,
      remaining_cost_micro_cny: 0,
      remaining_calls: 0,
      remaining_ms: 0,
    },
    PolicyVer: "channel-ingress-v1",
    DataClass: "internal",
    Deadline: new Date(input.now + authTTLMS + 10_000).toISOString(),
  };
  const payload = '{"request_hash":' + JSON.stringify(requestHash) +
    ',"execution_context":' + JSON.stringify(executionContext) +
    ',"expires_at_unix_nano":' + expiryNanos.toString() + "}";
  const encodedPayload = encodeBase64URL(new TextEncoder().encode(payload));
  const hmacKey = await crypto.subtle.importKey(
    "raw",
    new TextEncoder().encode(input.binding.hmacKey),
    { name: "HMAC", hash: "SHA-256" },
    false,
    ["sign"],
  );
  const signature = await crypto.subtle.sign(
    "HMAC",
    hmacKey,
    new TextEncoder().encode(encodedPayload),
  );
  const metadata = new grpc.Metadata();
  metadata.set(
    authMetadataKey,
    encodedPayload + "." + encodeBase64URL(new Uint8Array(signature)),
  );
  return metadata;
}

async function uuidV5(name: string): Promise<string> {
  const namespace = new Uint8Array([
    0x6b,
    0xa7,
    0xb8,
    0x11,
    0x9d,
    0xad,
    0x11,
    0xd1,
    0x80,
    0xb4,
    0x00,
    0xc0,
    0x4f,
    0xd4,
    0x30,
    0xc8,
  ]);
  const nameBytes = new TextEncoder().encode(name);
  const input = new Uint8Array(namespace.byteLength + nameBytes.byteLength);
  input.set(namespace);
  input.set(nameBytes, namespace.byteLength);
  const digest = new Uint8Array(await crypto.subtle.digest("SHA-1", input));
  const uuid = digest.slice(0, 16);
  const version = uuid[6];
  const variant = uuid[8];
  if (version === undefined || variant === undefined) {
    throw new Error("failed to derive event UUID");
  }
  uuid[6] = (version & 0x0f) | 0x50;
  uuid[8] = (variant & 0x3f) | 0x80;
  const hex = [...uuid].map((byte) => byte.toString(16).padStart(2, "0"));
  return hex.slice(0, 4).join("") + "-" + hex.slice(4, 6).join("") + "-" +
    hex.slice(6, 8).join("") + "-" + hex.slice(8, 10).join("") + "-" +
    hex.slice(10, 16).join("");
}

function encodeBase64URL(bytes: Uint8Array): string {
  let binary = "";
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replace(
    /=+$/u,
    "",
  );
}
