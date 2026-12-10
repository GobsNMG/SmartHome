import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";

import { MJPEGExtractor, SSEParser, parseApiError } from "./parsers.ts";

test("parseApiError parses Go API standard JSON error envelope", () => {
  const err = parseApiError(401, "Unauthorized", JSON.stringify({
    error: { code: "unauthorized", message: "valid Authorization: Bearer token required" },
  }));
  assert.equal(err.code, "unauthorized");
  assert.equal(err.message, "valid Authorization: Bearer token required");

  const conflict = parseApiError(409, "Conflict", JSON.stringify({
    error: { code: "conflict", message: "wrong PIN" },
  }));
  assert.equal(conflict.code, "conflict");
  assert.equal(conflict.message, "wrong PIN");

  const legacy = parseApiError(409, "Conflict", JSON.stringify({ error: "legacy error" }));
  assert.equal(legacy.message, "legacy error");
});

test("parseApiError handles non-JSON fallback safely", () => {
  const err = parseApiError(503, "Service Unavailable", "upstream unavailable");
  assert.equal(err.code, "service_unavailable");
  assert.equal(err.message, "Service Unavailable");
});

test("SSEParser handles split chunks, hello/state/event/heartbeat, and comments", () => {
  const parser = new SSEParser();
  const part1 = "retry: 2000\nevent: hello\ndata: {\"web\":\"abc123def456\",\"sim\":true}\n\n: keepalive\n\nevent: sta";
  const part2 = "te\ndata: {\"now\":\"2026-12-10T10:00:00Z\"}\n\nevent: heartbeat\ndata: {\"ts\":\"2026-12-10T10:00:15Z\"}\n\n";

  const first = parser.feed(part1);
  assert.equal(first.length, 1);
  assert.equal(first[0].event, "hello");
  assert.equal(JSON.parse(first[0].data).web, "abc123def456");

  const second = parser.feed(part2);
  assert.equal(second.length, 2);
  assert.equal(second[0].event, "state");
  assert.equal(second[1].event, "heartbeat");
});

test("MJPEGExtractor splits real two_frames.mjpg across arbitrary chunk sizes", () => {
  const fixturePath = path.resolve(import.meta.dirname, "../../../testdata/two_frames.mjpg");
  const raw = new Uint8Array(readFileSync(fixturePath));
  const header = new TextEncoder().encode("--frame\r\nContent-Type: image/jpeg\r\n\r\n");
  const wrapped = new Uint8Array(header.length + raw.length);
  wrapped.set(header, 0);
  wrapped.set(raw, header.length);

  const extractor = new MJPEGExtractor();
  const frames: Uint8Array[] = [];
  for (let i = 0; i < wrapped.length; i += 257) {
    frames.push(...extractor.feed(wrapped.subarray(i, Math.min(wrapped.length, i + 257))));
  }
  assert.equal(frames.length, 2);
  for (const frame of frames) {
    assert.equal(frame[0], 0xff);
    assert.equal(frame[1], 0xd8);
    assert.equal(frame[frame.length - 2], 0xff);
    assert.equal(frame[frame.length - 1], 0xd9);
  }
});
