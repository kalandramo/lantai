import { z } from "npm:zod@4.1.12";

const nonempty = z.string().min(1);
const integer64 = z.string().regex(/^(0|[1-9][0-9]*)$/).transform((v) =>
  BigInt(v)
).refine((v) => v <= (1n << 63n) - 1n);
const principalKind = z.enum(["user", "service", "agent", "trigger"]);
const dataClass = z.enum(["public", "internal", "confidential", "restricted"]);
const budgetSchema = z.strictObject({
  remainingTokens: z.bigint().nonnegative(),
  remainingCostMicroCNY: z.bigint().nonnegative(),
  remainingCalls: z.number().int().min(0).max(2147483647),
  remainingMS: z.bigint().nonnegative(),
}).readonly();
export const ExecutionContextSchema = z.strictObject({
  tenantId: nonempty,
  workspaceId: nonempty,
  principal: z.strictObject({ id: nonempty, kind: principalKind }).readonly(),
  runId: nonempty,
  nodeId: nonempty,
  attempt: z.number().int().min(1).max(2147483647),
  traceId: nonempty,
  policyVersion: nonempty,
  dataClass,
  deadlineUnixMS: z.number().int().positive().max(Number.MAX_SAFE_INTEGER),
  budget: budgetSchema,
}).readonly();
export type ExecutionContext = z.infer<typeof ExecutionContextSchema>;

const WireContextSchema = z.strictObject({
  tenant_id: nonempty,
  workspace_id: nonempty,
  principal_id: nonempty,
  principal_kind: principalKind,
  run_id: nonempty,
  node_id: nonempty,
  attempt: z.number().int().min(1).max(2147483647),
  trace_id: nonempty,
  policy_ver: nonempty,
  data_class: dataClass,
  deadline_unix_ms: integer64,
  budget: z.strictObject({
    remaining_tokens: integer64,
    remaining_cost_micro_cny: integer64,
    remaining_calls: z.number().int().min(0).max(2147483647),
    remaining_ms: integer64,
  }),
});

// This is the sole C7 wire-to-domain boundary; int64 budgets never pass through a float.
export function decodeExecutionContext(value: unknown): ExecutionContext {
  const wire = WireContextSchema.parse(value);
  return ExecutionContextSchema.parse({
    tenantId: wire.tenant_id,
    workspaceId: wire.workspace_id,
    principal: { id: wire.principal_id, kind: wire.principal_kind },
    runId: wire.run_id,
    nodeId: wire.node_id,
    attempt: wire.attempt,
    traceId: wire.trace_id,
    policyVersion: wire.policy_ver,
    dataClass: wire.data_class,
    deadlineUnixMS: Number(wire.deadline_unix_ms),
    budget: {
      remainingTokens: wire.budget.remaining_tokens,
      remainingCostMicroCNY: wire.budget.remaining_cost_micro_cny,
      remainingCalls: wire.budget.remaining_calls,
      remainingMS: wire.budget.remaining_ms,
    },
  });
}
