import { z } from "npm:zod@4.1.12";
import type { ExecutionContext } from "./context.ts";
export { decodeExecutionContext, ExecutionContextSchema } from "./context.ts";
export type { ExecutionContext } from "./context.ts";

export const NodeResultSchema = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("ok"), output: z.json() }),
  z.strictObject({
    kind: z.literal("error"),
    code: z.enum([
      "input_schema_invalid",
      "output_schema_invalid",
      "code_failed",
      "deadline_exceeded",
      "cancelled",
    ]),
  }),
]);
export type NodeResult = z.infer<typeof NodeResultSchema>;
export type CodeNode = {
  readonly kind: "code_node";
  execute(input: unknown, context: ExecutionContext): Promise<NodeResult>;
};

export function defineCodeNode<I extends z.ZodType, O extends z.ZodType>(
  options: {
    input: I;
    output: O;
    run(
      input: z.infer<I>,
      context: ExecutionContext,
    ): z.infer<O> | Promise<z.infer<O>>;
  },
): CodeNode {
  return {
    kind: "code_node",
    async execute(input, context) {
      const parsed = options.input.safeParse(input);
      if (!parsed.success) {
        return { kind: "error", code: "input_schema_invalid" };
      }
      try {
        const output = options.output.safeParse(
          await options.run(parsed.data, context),
        );
        if (!output.success) {
          return { kind: "error", code: "output_schema_invalid" };
        }
        const result = NodeResultSchema.safeParse({
          kind: "ok",
          output: output.data,
        });
        return result.success
          ? result.data
          : { kind: "error", code: "output_schema_invalid" };
      } catch {
        return { kind: "error", code: "code_failed" };
      }
    },
  };
}
