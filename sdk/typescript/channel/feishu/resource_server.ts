import * as Lark from "@larksuiteoapi/node-sdk";
import { Readable } from "node:stream";

const resourcePath = "/internal/feishu/files";

export function startFeishuResourceServer(input: {
  appId: string;
  appSecret: string;
  token: string;
  address?: string;
}): Deno.HttpServer<Deno.NetAddr> {
  const client = new Lark.Client({
    appId: input.appId,
    appSecret: input.appSecret,
    logger: {
      error: () => {},
      warn: () => {},
      info: () => {},
      debug: () => {},
      trace: () => {},
    },
  });
  const [hostname, portText] = (input.address ?? "127.0.0.1:9093").split(":");
  const port = Number(portText);
  if (hostname !== "127.0.0.1" || !Number.isSafeInteger(port) || port < 1 || port > 65535) {
    throw new Error("Feishu resource server address must be a loopback host and valid port");
  }
  return Deno.serve({ hostname, port }, async (request) => {
    if (request.method !== "GET" || new URL(request.url).pathname !== resourcePath) {
      return new Response("not found", { status: 404 });
    }
    if (request.headers.get("x-lantai-resource-token") !== input.token) {
      return new Response("unauthorized", { status: 401 });
    }
    const url = new URL(request.url);
    const messageId = url.searchParams.get("message_id");
    const fileKey = url.searchParams.get("file_key");
    if (!messageId || !fileKey) return new Response("bad request", { status: 400 });
    try {
      const result = await client.im.v1.messageResource.get({
        params: { type: "file" },
        path: { message_id: messageId, file_key: fileKey },
      });
      const headers = new Headers();
      const contentType = result.headers?.["content-type"];
      const contentLength = result.headers?.["content-length"];
      if (typeof contentType === "string") headers.set("content-type", contentType);
      if (typeof contentLength === "string") headers.set("content-length", contentLength);
      return new Response(Readable.toWeb(result.getReadableStream()), { status: 200, headers });
    } catch {
      return new Response("resource unavailable", { status: 502 });
    }
  });
}
