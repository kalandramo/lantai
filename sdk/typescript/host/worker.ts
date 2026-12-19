/// <reference no-default-lib="true" />
/// <reference lib="deno.worker" />
import { z } from "zod";
import { ExecutionContextSchema } from "../context.ts";
import { NodeResultSchema } from "../mod.ts";

const JobSchema = z.strictObject({
  kind: z.literal("invoke"),
  entry: z.string().startsWith("file:"),
  input: z.unknown(),
  context: ExecutionContextSchema,
});
const PreloadSchema = z.strictObject({
  kind: z.literal("preload"),
  entry: z.string().startsWith("file:"),
});
self.onmessage = async (event: MessageEvent<unknown>) => {
  try {
    const message = z.union([JobSchema, PreloadSchema]).parse(event.data);
    const entry = message.entry;
    const moduleValue: unknown = await import(entry);
    if (message.kind === "preload") {
      self.postMessage({ kind: "preloaded" });
      return;
    }
    if (
      typeof moduleValue !== "object" || moduleValue === null ||
      !("default" in moduleValue)
    ) throw new Error("invalid module");
    const node = moduleValue.default;
    if (
      typeof node !== "object" || node === null || !("kind" in node) ||
      node.kind !== "code_node" || !("execute" in node) ||
      typeof node.execute !== "function"
    ) throw new Error("invalid code node");
    const result: unknown = await node.execute(message.input, message.context);
    self.postMessage(NodeResultSchema.parse(result));
  } catch {
    self.postMessage({ kind: "error", code: "code_failed" });
  }
};
