import * as grpc from "@grpc/grpc-js";
import { loadSync } from "@grpc/proto-loader";
import { fileURLToPath } from "node:url";
import type { PluginServiceHandlers } from "./gen/plugin/v1/PluginService.ts";
export type { InvokeRequest__Output } from "./gen/plugin/v1/InvokeRequest.ts";
export type { InvokeResponse } from "./gen/plugin/v1/InvokeResponse.ts";
export type { PluginServiceHandlers } from "./gen/plugin/v1/PluginService.ts";

export function pluginServer(handlers: PluginServiceHandlers): grpc.Server {
  const definitions = loadSync(
    fileURLToPath(
      new URL("../../proto/plugin/v1/plugin.proto", import.meta.url),
    ),
    {
      keepCase: true,
      longs: String,
      enums: String,
      defaults: true,
      oneofs: true,
    },
  );
  const service = definitions["plugin.v1.PluginService"];
  if (service === undefined || "format" in service) {
    throw new Error("C7 service definition is missing");
  }
  const server = new grpc.Server({
    "grpc.max_receive_message_length": 2 << 20,
    "grpc.max_send_message_length": 2 << 20,
  });
  server.addService(service, handlers);
  return server;
}

export async function bindPlugin(
  server: grpc.Server,
  socket: string,
): Promise<void> {
  await new Promise<void>((resolve, reject) => {
    server.bindAsync(
      "unix:" + socket,
      grpc.ServerCredentials.createInsecure(),
      (error) => error ? reject(error) : resolve(),
    );
  });
  await Deno.chmod(socket, 0o600);
}
