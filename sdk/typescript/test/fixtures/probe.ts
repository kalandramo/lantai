import { z } from "zod";
import { defineCodeNode } from "../../mod.ts";
let calls = 0;
export default defineCodeNode({
  input: z.discriminatedUnion("kind", [
    z.strictObject({ kind: z.literal("identity") }),
    z.strictObject({
      kind: z.literal("permissions"),
      url: z.url(),
      path: z.string(),
    }),
    z.strictObject({ kind: z.literal("busy") }),
    z.strictObject({ kind: z.literal("large") }),
    z.strictObject({ kind: z.literal("throw") }),
  ]),
  output: z.json(),
  async run(input, context) {
    switch (input.kind) {
      case "identity":
        return {
          calls: ++calls,
          tenant: context.tenantId,
          workspace: context.workspaceId,
          principal: context.principal.id,
          run: context.runId,
          node: context.nodeId,
          attempt: context.attempt,
          trace: context.traceId,
          policy: context.policyVersion,
          data_class: context.dataClass,
          tokens: context.budget.remainingTokens.toString(),
          cost: context.budget.remainingCostMicroCNY.toString(),
          budget_calls: context.budget.remainingCalls,
          ms: context.budget.remainingMS.toString(),
          deadline: context.deadlineUnixMS,
        };
      case "permissions": {
        let env = false, net = false, file = false, run = false;
        try {
          Deno.env.get("LANTAI_P0_SENTINEL");
        } catch {
          env = true;
        }
        try {
          await fetch(input.url);
        } catch {
          net = true;
        }
        try {
          await Deno.readTextFile(input.path);
        } catch {
          file = true;
        }
        try {
          await new Deno.Command("sh", { args: ["-c", "true"] }).output();
        } catch {
          run = true;
        }
        return { env, net, file, run };
      }
      case "large":
        return "x".repeat(1 << 20);
      case "busy":
        for (;;) calls++;
      case "throw":
        throw new Error("sensitive-input-must-not-escape");
    }
  },
});
