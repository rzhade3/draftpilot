// Chrome Native Messaging host for DraftPilot.
//
// Chrome launches this process on demand (chrome.runtime.connectNative) and
// communicates over stdin/stdout. There is no network port: the host manifest's
// `allowed_origins` pins our exact extension ID, so only DraftPilot can connect.
//
// Wire format (Chrome Native Messaging):
//   [4-byte message length in native byte order][UTF-8 JSON message]
//
// Request:  { id, type, payload }
// Response: { id, ok: true, data } | { id, ok: false, error }
//
// stdout is reserved exclusively for framed messages, so all logging is routed
// to stderr (see the console overrides below).

import os from "os";
import { dispatch } from "./handlers.js";
import { closeDb } from "./database.js";
import { stopCopilotClient } from "./copilot.js";

// Anything written to stdout that is not a framed message corrupts the stream.
// Force every console method to stderr.
console.log = (...args: unknown[]) => console.error(...args);
console.info = (...args: unknown[]) => console.error(...args);
console.debug = (...args: unknown[]) => console.error(...args);

const NATIVE: "LE" | "BE" = os.endianness();

// Chrome caps host -> extension messages at 1 MB; guard so we fail loudly
// instead of having Chrome silently drop the message and disconnect.
const MAX_MESSAGE_BYTES = 1024 * 1024;

function readUInt32(buf: Buffer, offset: number): number {
  return NATIVE === "LE" ? buf.readUInt32LE(offset) : buf.readUInt32BE(offset);
}

function uint32Buffer(value: number): Buffer {
  const b = Buffer.alloc(4);
  if (NATIVE === "LE") b.writeUInt32LE(value, 0);
  else b.writeUInt32BE(value, 0);
  return b;
}

function send(message: unknown): void {
  let json = Buffer.from(JSON.stringify(message), "utf8");
  if (json.length > MAX_MESSAGE_BYTES) {
    // Replace the over-sized payload with a structured error referencing the
    // same request id so the extension's pending promise still resolves.
    const id = (message as { id?: unknown })?.id;
    json = Buffer.from(
      JSON.stringify({
        id,
        ok: false,
        error: `Response too large for native messaging (${json.length} bytes > 1 MB limit)`,
      }),
      "utf8"
    );
  }
  process.stdout.write(uint32Buffer(json.length));
  process.stdout.write(json);
}

async function handleRequest(req: {
  id?: unknown;
  type?: string;
  payload?: Record<string, any>;
}): Promise<void> {
  const { id, type, payload } = req || {};
  try {
    if (!type || typeof type !== "string") {
      throw new Error("Request is missing a 'type'");
    }
    const data = await dispatch(type, payload ?? {});
    send({ id, ok: true, data });
  } catch (err: any) {
    send({ id, ok: false, error: err?.message || String(err) });
  }
}

// Accumulate stdin chunks and emit one handleRequest per complete frame.
// Requests are dispatched concurrently; responses are correlated by `id`.
let buffer = Buffer.alloc(0);

function drain(): void {
  while (buffer.length >= 4) {
    const length = readUInt32(buffer, 0);
    if (buffer.length < 4 + length) break; // wait for the rest of the frame
    const body = buffer.subarray(4, 4 + length);
    buffer = buffer.subarray(4 + length);
    let req: any;
    try {
      req = JSON.parse(body.toString("utf8"));
    } catch {
      send({ ok: false, error: "Malformed JSON message" });
      continue;
    }
    void handleRequest(req);
  }
}

process.stdin.on("data", (chunk: Buffer) => {
  buffer = Buffer.concat([buffer, chunk]);
  drain();
});

let shuttingDown = false;
async function shutdown(code = 0): Promise<void> {
  if (shuttingDown) return;
  shuttingDown = true;
  try {
    closeDb();
  } catch {}
  try {
    await stopCopilotClient();
  } catch {}
  process.exit(code);
}

// Chrome closing the port ends stdin; clean up and exit.
process.stdin.on("end", () => void shutdown(0));
process.stdin.on("close", () => void shutdown(0));
process.on("SIGINT", () => void shutdown(0));
process.on("SIGTERM", () => void shutdown(0));

console.error("DraftPilot native messaging host started");
