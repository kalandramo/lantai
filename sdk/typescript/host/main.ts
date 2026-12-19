import { z } from "zod";
import { Buffer } from "node:buffer";
import { fileURLToPath, pathToFileURL } from "node:url";
import { decodeExecutionContext, type ExecutionContext } from "../context.ts";
import { type NodeResult, NodeResultSchema } from "../mod.ts";
import {
  bindPlugin,
  type InvokeResponse,
  pluginServer,
  type PluginServiceHandlers,
} from "../protocol.ts";

const [socket, tenant, target, entryArg] = z.tuple([
  z.string().startsWith("/"),
  z.string().min(1),
  z.string().min(1),
  z.string().startsWith("/"),
]).parse(Deno.args);
const entry = Deno.realPathSync(entryArg);
const sdkRoot = fileURLToPath(new URL("../", import.meta.url));
const maximumPayload = 1 << 20;
const active = new Set<Job>();
let draining = false;
type Job = { done: Promise<NodeResult>; stop(): void };

function launch(
  input: unknown,
  context: ExecutionContext,
  deadline: number,
): Job {
  const { promise, resolve } = Promise.withResolvers<NodeResult>();
  const worker = new Worker(new URL("./worker.ts", import.meta.url), {
    type: "module",
    deno: {
      permissions: {
        read: [sdkRoot, entry],
        write: false,
        net: false,
        env: false,
        run: false,
        ffi: false,
        sys: false,
        import: false,
      },
    },
  });
  let finished = false;
  const job: Job = {
    done: promise,
    stop: () => finish({ kind: "error", code: "cancelled" }),
  };
  const timer = setTimeout(
    () => finish({ kind: "error", code: "deadline_exceeded" }),
    Math.max(0, deadline - Date.now()),
  );
  function finish(result: NodeResult): void {
    if (finished) return;
    finished = true;
    clearTimeout(timer);
    worker.terminate();
    active.delete(job);
    resolve(result);
  }
  worker.onmessage = (event: MessageEvent<unknown>) => {
    const result = NodeResultSchema.safeParse(event.data);
    finish(
      result.success ? result.data : { kind: "error", code: "code_failed" },
    );
  };
  worker.onerror = (event) => {
    event.preventDefault();
    finish({ kind: "error", code: "code_failed" });
  };
  active.add(job);
  worker.postMessage({
    kind: "invoke",
    entry: pathToFileURL(entry).href,
    input,
    context,
  });
  return job;
}

async function warmModule(entry: string): Promise<void> {
  const worker = new Worker(new URL("./worker.ts", import.meta.url), {
    type: "module",
    deno: {
      permissions: {
        read: [sdkRoot, entry],
        write: false,
        net: false,
        env: false,
        run: false,
        ffi: false,
        sys: false,
        import: false,
      },
    },
  });
  await new Promise<void>((resolve, reject) => {
    worker.onerror = (event) => {
      event.preventDefault();
      reject(new Error("worker module preload failed"));
    };
    worker.onmessage = (event: MessageEvent<unknown>) => {
      if (
        typeof event.data === "object" && event.data !== null &&
        "kind" in event.data && event.data.kind === "preloaded"
      ) {
        resolve();
        return;
      }
      reject(new Error("worker module preload returned an invalid result"));
    };
    worker.postMessage({
      kind: "preload",
      entry: pathToFileURL(entry).href,
    });
  }).finally(() => worker.terminate());
}

function failure(
  code: string,
  denied = false,
  retryable = false,
): InvokeResponse {
  return {
    error: {
      class: denied
        ? "ERROR_CLASS_POLICY_DENIED"
        : retryable
        ? "ERROR_CLASS_RETRYABLE"
        : "ERROR_CLASS_FATAL",
      code,
      message: "Code Node invocation rejected",
    },
  };
}

const handlers: PluginServiceHandlers = {
  Health(_call, callback) {
    callback(null, {
      state: draining ? "STATE_DRAINING" : "STATE_READY",
      inflight: active.size,
      version: "p0.7",
    });
  },
  async Drain(call, callback) {
    draining = true;
    const parsed = z.string().regex(/^[0-9]+$/).transform(Number).pipe(
      z.number().int().positive().max(Number.MAX_SAFE_INTEGER),
    ).safeParse(call.request.deadline_unix_ms);
    const deadline = parsed.success ? parsed.data : Date.now();
    const timer = setTimeout(() => {
      for (const job of active) job.stop();
    }, Math.max(0, Math.min(deadline - Date.now(), 30000)));
    await Promise.allSettled([...active].map((job) => job.done));
    clearTimeout(timer);
    callback(null, { inflight_remaining: active.size });
  },
  async Invoke(call, callback) {
    if (draining) {
      callback(null, failure("draining", false, true));
      return;
    }
    if (active.size >= 10) {
      callback(null, failure("concurrency_limit", false, true));
      return;
    }
    const started = performance.now();
    let context: ExecutionContext;
    try {
      context = decodeExecutionContext(call.request.ctx);
    } catch {
      callback(null, failure("incomplete_context"));
      return;
    }
    if (context.tenantId !== tenant) {
      callback(null, failure("tenant_mismatch", true));
      return;
    }
    if (call.request.kind !== "code_node" || call.request.target !== target) {
      callback(null, failure("unknown_target"));
      return;
    }
    if (context.deadlineUnixMS <= Date.now()) {
      callback(null, failure("deadline_exceeded", false, true));
      return;
    }
    if (call.request.input_json.byteLength > maximumPayload) {
      callback(null, failure("input_too_large"));
      return;
    }
    let input: unknown;
    try {
      input = JSON.parse(
        new TextDecoder("utf-8", { fatal: true }).decode(
          call.request.input_json,
        ),
      );
    } catch {
      callback(null, failure("invalid_input_json"));
      return;
    }
    let job: Job;
    try {
      job = launch(
        input,
        context,
        Math.min(context.deadlineUnixMS, Date.now() + 30000),
      );
    } catch {
      callback(null, failure("worker_start_failed", false, true));
      return;
    }
    call.once("cancelled", job.stop);
    const result = await job.done;
    call.off("cancelled", job.stop);
    const elapsed = Math.max(0, Math.floor(performance.now() - started));
    if (result.kind === "error") {
      callback(null, {
        ...failure(
          result.code,
          false,
          result.code === "deadline_exceeded" || result.code === "cancelled",
        ),
        duration_ms: elapsed,
      });
      return;
    }
    const output = Buffer.from(JSON.stringify(result.output));
    if (output.byteLength > maximumPayload) {
      callback(null, failure("output_too_large"));
      return;
    }
    callback(null, {
      output_json: output,
      duration_ms: elapsed,
      usage: { wall_ms: elapsed },
    });
  },
};
const server = pluginServer(handlers);
await warmModule(entry);
await bindPlugin(server, socket);
let stopping = false;
function stop(): void {
  if (stopping) return;
  stopping = true;
  Deno.removeSignalListener("SIGTERM", stop);
  Deno.removeSignalListener("SIGINT", stop);
  draining = true;
  for (const job of active) job.stop();
  const forceTimer = setTimeout(() => {
    server.forceShutdown();
    Deno.exit(0);
  }, 5000);
  server.tryShutdown(() => {
    clearTimeout(forceTimer);
    Deno.exit(0);
  });
}
Deno.addSignalListener("SIGTERM", stop);
Deno.addSignalListener("SIGINT", stop);
