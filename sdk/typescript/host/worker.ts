/// <reference no-default-lib="true" />
/// <reference lib="deno.worker" />
import { z } from "zod";
import { ExecutionContextSchema } from "../context.ts";
import { NodeResultSchema } from "../mod.ts";

const JobSchema = z.strictObject({
  entry: z.string().startsWith("file:"),
  input: z.unknown(),
  context: ExecutionContextSchema,
});
self.onmessage = async (event: MessageEvent<unknown>) => {
  try {
    const job = JobSchema.parse(event.data);
    const moduleValue: unknown = await import(job.entry);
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
    const result: unknown = await node.execute(job.input, job.context);
    self.postMessage(NodeResultSchema.parse(result));
  } catch {
    self.postMessage({ kind: "error", code: "code_failed" });
  }
};
