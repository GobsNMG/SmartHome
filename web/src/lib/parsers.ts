// Pure, DOM-independent parsers for SmartHome Go API error envelopes,
// Server-Sent Events (SSE) streams, and multipart MJPEG JPEG frame streams.

export interface ParsedError {
  code: string;
  message: string;
}

/** Parses SmartHome's standard {"error":{"code","message"}} JSON envelope. */
export function parseApiError(status: number, statusText: string, rawBody: string): ParsedError {
  const fallbackCode = status === 401 ? "unauthorized" : status === 403 ? "forbidden" : status === 503 ? "service_unavailable" : "http_error";
  const fallbackMessage = statusText || `HTTP ${status}`;
  if (!rawBody.trim()) {
    return { code: fallbackCode, message: fallbackMessage };
  }
  try {
    const parsed = JSON.parse(rawBody) as { error?: string | { code?: string; message?: string } };
    if (typeof parsed.error === "string" && parsed.error.trim()) {
      return { code: fallbackCode, message: parsed.error };
    }
    if (parsed.error && typeof parsed.error === "object") {
      return {
        code: typeof parsed.error.code === "string" && parsed.error.code ? parsed.error.code : fallbackCode,
        message: typeof parsed.error.message === "string" && parsed.error.message ? parsed.error.message : fallbackMessage,
      };
    }
  } catch {
    // Non-JSON response body (e.g. proxy error text).
  }
  return { code: fallbackCode, message: fallbackMessage };
}

export interface SSEMessage {
  event: string;
  data: string;
}

/**
 * Incremental Server-Sent Events parser for fetch() ReadableStream responses.
 * Enables Authorization: Bearer authentication on /api/stream without URL tokens.
 */
export class SSEParser {
  private buffer = "";
  private eventName = "message";
  private dataLines: string[] = [];

  feed(chunk: string): SSEMessage[] {
    this.buffer += chunk.replace(/\r\n/g, "\n").replace(/\r/g, "\n");
    const out: SSEMessage[] = [];
    for (;;) {
      const nl = this.buffer.indexOf("\n");
      if (nl < 0) break;
      const line = this.buffer.slice(0, nl);
      this.buffer = this.buffer.slice(nl + 1);

      if (line === "") {
        if (this.dataLines.length > 0) {
          out.push({ event: this.eventName, data: this.dataLines.join("\n") });
        }
        this.eventName = "message";
        this.dataLines = [];
        continue;
      }
      if (line.startsWith(":")) {
        continue; // SSE comment / ping
      }
      const colon = line.indexOf(":");
      const field = colon < 0 ? line : line.slice(0, colon);
      let value = colon < 0 ? "" : line.slice(colon + 1);
      if (value.startsWith(" ")) value = value.slice(1);
      if (field === "event") {
        this.eventName = value || "message";
      } else if (field === "data") {
        this.dataLines.push(value);
      }
    }
    return out;
  }
}

const MAX_MJPEG_BUFFER = 8 * 1024 * 1024;

/**
 * Incremental JPEG frame extractor for authenticated fetch() streams of
 * /api/camera.mjpg (multipart/x-mixed-replace; boundary=frame).
 * Matches internal/camera/camera.go's SOI (FF D8) .. EOI (FF D9) framing.
 */
export class MJPEGExtractor {
  private buf = new Uint8Array(0);

  feed(chunk: Uint8Array): Uint8Array[] {
    if (chunk.length === 0) return [];
    const merged = new Uint8Array(this.buf.length + chunk.length);
    merged.set(this.buf, 0);
    merged.set(chunk, this.buf.length);
    let data = merged;

    const frames: Uint8Array[] = [];
    for (;;) {
      const soi = indexOfPair(data, 0xff, 0xd8, 0);
      if (soi < 0) {
        data = data.length > 0 ? data.slice(data.length - 1) : new Uint8Array(0);
        break;
      }
      const eoi = indexOfPair(data, 0xff, 0xd9, soi + 2);
      if (eoi < 0) {
        data = soi > 0 ? data.slice(soi) : data;
        break;
      }
      const end = eoi + 2;
      frames.push(data.slice(soi, end));
      data = data.slice(end);
    }

    if (data.length > MAX_MJPEG_BUFFER) {
      data = new Uint8Array(0);
    }
    this.buf = data;
    return frames;
  }
}

function indexOfPair(buf: Uint8Array, a: number, b: number, from: number): number {
  for (let i = from; i + 1 < buf.length; i++) {
    if (buf[i] === a && buf[i + 1] === b) return i;
  }
  return -1;
}
