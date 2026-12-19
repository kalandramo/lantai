const port = Number(Deno.env.get("LANTAI_PLUGIN_PORT") ?? "25051");
const socketPath = Deno.env.get("LANTAI_PLUGIN_SOCKET") ?? "/run/lantai/plugin.sock";

const listener = Deno.listen({ hostname: "0.0.0.0", port });

type ByteReader = ReadableStreamDefaultReader<Uint8Array>;
type ByteWriter = WritableStreamDefaultWriter<Uint8Array>;

async function relay(reader: ByteReader, writer: ByteWriter): Promise<void> {
  for (;;) {
    const chunk = await reader.read();
    if (chunk.done) return;
    await writer.write(chunk.value);
  }
}

async function connectHost(): Promise<Deno.Conn> {
  for (;;) {
    try {
      return await Deno.connect({ transport: "unix", path: socketPath });
    } catch {
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
  }
}

async function handle(conn: Deno.Conn): Promise<void> {
  const reader = conn.readable.getReader();
  const writer = conn.writable.getWriter();
  try {
    const first = await reader.read();
    if (first.done) return;

    const prefix = new TextDecoder().decode(first.value);
    if (prefix.startsWith("GET ") || prefix.startsWith("HEAD ") || prefix.startsWith("OPTIONS ")) {
      const body = "{\"status\":\"ok\"}\n";
      const response =
        `HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: ${body.length}\r\nConnection: close\r\n\r\n${body}`;
      await writer.write(new TextEncoder().encode(response));
      await writer.close();
      return;
    }

    const host = await connectHost();
    const hostReader = host.readable.getReader();
    const hostWriter = host.writable.getWriter();
    try {
      await hostWriter.write(first.value);
      await Promise.allSettled([
        relay(reader, hostWriter),
        relay(hostReader, writer),
      ]);
    } finally {
      hostReader.releaseLock();
      hostWriter.releaseLock();
      host.close();
    }
  } finally {
    reader.releaseLock();
    writer.releaseLock();
    conn.close();
  }
}

for await (const conn of listener) {
  handle(conn).catch(() => {
    try {
      conn.close();
    } catch {
      // The handler closes the connection in its finally block.
    }
  });
}
