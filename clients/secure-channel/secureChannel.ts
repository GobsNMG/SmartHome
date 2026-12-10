/**
 * The phone's side of the hub's encrypted channel (docs/API_CONTRACT.md §2.3).
 *
 * Copy this file into the app as is. It needs three small pure-JavaScript
 * libraries, which run in Expo Go:
 *
 *   npx expo install react-native-get-random-values
 *   npm install @noble/curves@2 @noble/ciphers@2 @noble/hashes@2
 *
 * and `import 'react-native-get-random-values'` once, first thing in the
 * app's entry file, so the libraries get secure randomness.
 *
 * What it gives the app:
 *   - newPhoneKeys / keysFromSecret / secretOf: the phone's own key pair. Keep
 *     secretOf(keys) in SecureStore, one per home; it never leaves the phone.
 *   - pairSecurely: pair with the code and the Pi's key from the QR.
 *   - SecureHubClient: every API call, sealed; and the live stream.
 *   - imageDataURI: a camera frame or snapshot, ready for <Image>.
 *
 * Nothing in here logs or returns a secret.
 */
import { xchacha20poly1305 } from '@noble/ciphers/chacha.js';
import { x25519 } from '@noble/curves/ed25519.js';
import { hkdf } from '@noble/hashes/hkdf.js';
import { sha256 } from '@noble/hashes/sha2.js';

// The labels are part of the protocol: the hub uses the same bytes.
const LABEL = {
  static: 'smarthome/v1/static',
  pair: 'smarthome/v1/pair',
  paired: 'smarthome/v1/paired',
  hello: 'smarthome/v1/hello',
  helloOK: 'smarthome/v1/hello-ok',
  session: 'smarthome/v1/session',
  req: 'smarthome/v1/req',
  res: 'smarthome/v1/res',
  sse: 'smarthome/v1/sse',
} as const;

const NONCE = 24;
const DEFAULT_TIMEOUT_MS = 8000;

export type FetchLike = (url: string, init: { method: string; headers: Record<string, string>; body: string; signal?: AbortSignal }) => Promise<{
  status: number;
  text(): Promise<string>;
}>;

export type SecureErrorCode =
  | 'invalid_key' // the QR's key or a stored secret is not a key
  | 'pair_refused' // wrong, used or expired code (401), or the home is full (409)
  | 'phone_removed' // this phone is no longer paired: drop the home, pair again
  | 'bad_reply' // a reply did not open: someone in between, or another device posing as the Pi
  | 'network' // no answer
  | 'http'; // the route answered with an error: see status and apiCode

export class SecureHubError extends Error {
  constructor(
    readonly code: SecureErrorCode,
    message: string,
    readonly status = 0,
    readonly apiCode = '',
  ) {
    super(message);
    this.name = 'SecureHubError';
  }
}

// ------------------------------------------------------------------ keys

export interface PhoneKeys {
  secretKey: Uint8Array;
  publicKey: Uint8Array;
}

export function newPhoneKeys(): PhoneKeys {
  const secretKey = x25519.utils.randomSecretKey();
  return { secretKey, publicKey: x25519.getPublicKey(secretKey) };
}

/** The text to keep in SecureStore for these keys. */
export function secretOf(keys: PhoneKeys): string {
  return b64encode(keys.secretKey);
}

export function keysFromSecret(secret: string): PhoneKeys {
  const secretKey = b64decode(secret);
  if (secretKey.length !== 32) throw new SecureHubError('invalid_key', 'stored phone key is not a key');
  return { secretKey, publicKey: x25519.getPublicKey(secretKey) };
}

/** The key this phone shares with one Pi: X25519, then HKDF-SHA256. */
function sharedKey(keys: PhoneKeys, hubKey: string): Uint8Array {
  const hubPub = b64decode(hubKey);
  if (hubPub.length !== 32) throw new SecureHubError('invalid_key', "the QR code does not carry the Pi's key");
  let dh: Uint8Array;
  try {
    dh = x25519.getSharedSecret(keys.secretKey, hubPub); // refuses low-order keys
  } catch {
    throw new SecureHubError('invalid_key', "the QR code does not carry the Pi's key");
  }
  return hkdf(sha256, dh, undefined, concat(utf8(LABEL.static), hubPub, keys.publicKey), 32);
}

// ------------------------------------------------------------------ pairing

export interface SecurePairing {
  id: string; // the phone's id on this Pi: keep it next to the key
  name: string;
  home: string;
  hub: string; // the address that answered
}

/**
 * Pairs with the code and the Pi's key from the QR. The code goes sealed to
 * the Pi's key, and the reply must open with it: only that Pi can answer.
 * Tries each address in turn, like the token pairing.
 */
export async function pairSecurely(opts: {
  hubs: string[];
  hubKey: string; // the QR's "key"
  code: string;
  name: string;
  keys: PhoneKeys;
  fetch?: FetchLike;
  timeoutMs?: number;
}): Promise<SecurePairing> {
  const key = sharedKey(opts.keys, opts.hubKey);
  const pub = opts.keys.publicKey;
  const body = JSON.stringify({
    pub: b64encode(pub),
    box: b64encode(seal(key, utf8(JSON.stringify({ code: opts.code, name: opts.name })), utf8(LABEL.pair), pub)),
  });
  let last: SecureHubError = new SecureHubError('network', 'no hub address in the QR code');
  for (const hub of opts.hubs) {
    let res;
    try {
      res = await post(opts.fetch, hub + '/api/pair', body, 'application/json', opts.timeoutMs ?? 5000);
    } catch (e) {
      last = asNetworkError(e);
      continue; // the next address
    }
    const text = await res.text();
    if (res.status === 401 || res.status === 409) {
      throw new SecureHubError('pair_refused', apiMessage(text, 'the code was refused'), res.status, apiCodeOf(text));
    }
    if (res.status !== 200) throw httpError(res.status, text);
    let out: { id?: unknown; box?: unknown };
    let reply: { id?: unknown; name?: unknown; home?: unknown };
    try {
      out = JSON.parse(text);
      reply = JSON.parse(fromUtf8(open(key, b64decode(String(out.box)), utf8(LABEL.paired), pub)));
    } catch {
      throw new SecureHubError('bad_reply', 'the reply did not come from the Pi in the QR code');
    }
    if (typeof reply.id !== 'string' || reply.id !== out.id || typeof reply.home !== 'string') {
      throw new SecureHubError('bad_reply', 'the reply did not come from the Pi in the QR code');
    }
    return { id: reply.id, name: String(reply.name ?? ''), home: reply.home, hub };
  }
  throw last;
}

// ------------------------------------------------------------------ sessions

interface Session {
  sid: Uint8Array;
  key: Uint8Array;
  seq: number;
}

export interface SecureReply {
  status: number;
  contentType: string;
  body: Uint8Array;
  text(): string;
  json<T = unknown>(): T;
}

export interface StreamMessage {
  event: string;
  data: unknown;
}

/**
 * Talks to one Pi over the encrypted channel. Opens a session on first use,
 * and a new one when the Pi says it expired.
 */
export class SecureHubClient {
  private readonly key: Uint8Array;
  private session: Session | null = null;
  private opening: Promise<Session> | null = null;

  constructor(
    private readonly opts: {
      hub: string; // e.g. http://192.168.0.103:8080
      hubKey: string; // the QR's "key", kept with the home
      phoneId: string; // from pairSecurely
      keys: PhoneKeys;
      fetch?: FetchLike;
      timeoutMs?: number;
    },
  ) {
    this.key = sharedKey(opts.keys, opts.hubKey);
  }

  /** Any API route, e.g. request('POST', '/api/door/lock', {}). */
  async request(method: 'GET' | 'POST', path: string, body?: unknown): Promise<SecureReply> {
    for (let attempt = 0; ; attempt++) {
      const s = await this.current();
      const seq = ++s.seq;
      const env = this.envelope(s, seq, method, path, body);
      const res = await post(this.opts.fetch, this.opts.hub + '/api/s', env, 'text/plain', this.timeout());
      const text = await res.text();
      const code = apiCodeOf(text);
      if (res.status === 401 && code === 'session_expired' && attempt === 0) {
        this.drop(s);
        continue; // one new session, then the same call
      }
      if (res.status === 401 && code === 'phone_removed') throw this.removed(s);
      if (res.status !== 200) throw httpError(res.status, text);
      return reply(open(s.key, b64decodeOr(text), utf8(LABEL.res), s.sid, u64(seq)));
    }
  }

  /** request(), then the JSON body; throws SecureHubError('http') on an error status. */
  async json<T = unknown>(method: 'GET' | 'POST', path: string, body?: unknown): Promise<T> {
    const r = await this.request(method, path, body);
    if (r.status >= 400) throw httpError(r.status, r.text());
    return r.json<T>();
  }

  /**
   * What the app needs to open the live stream with its own XHR: POST `url`
   * with `headers` and `body`, then hand every new piece of responseText to
   * `decoder.push`, which returns the messages it completed. A decoder that
   * throws means the stream was tampered with or broke: reconnect.
   */
  async openStream(): Promise<{ url: string; headers: Record<string, string>; body: string; decoder: StreamDecoder }> {
    const s = await this.current();
    const seq = ++s.seq;
    return {
      url: this.opts.hub + '/api/s/stream',
      headers: { 'Content-Type': 'text/plain', 'X-Smarthome': '1' },
      body: this.envelope(s, seq, 'GET', '/api/stream'),
      decoder: new StreamDecoder(s.key, s.sid, seq),
    };
  }

  /** Forget the session (e.g. when the app goes to the background). */
  close(): void {
    this.session = null;
  }

  private timeout(): number {
    return this.opts.timeoutMs ?? DEFAULT_TIMEOUT_MS;
  }

  private drop(s: Session): void {
    if (this.session === s) this.session = null;
  }

  private removed(s: Session): SecureHubError {
    this.drop(s);
    return new SecureHubError('phone_removed', 'this phone is no longer paired with this home', 401);
  }

  private envelope(s: Session, seq: number, method: string, path: string, body?: unknown): string {
    const inner: Record<string, unknown> = { m: method, p: path };
    if (body !== undefined) inner.b = body;
    const box = seal(s.key, utf8(JSON.stringify(inner)), utf8(LABEL.req), s.sid, u64(seq));
    return b64encode(concat(s.sid, u64(seq), box));
  }

  private current(): Promise<Session> {
    if (this.session) return Promise.resolve(this.session);
    if (!this.opening) {
      this.opening = this.hello().finally(() => {
        this.opening = null;
      });
    }
    return this.opening;
  }

  // hello: both sides bring a throwaway key and fresh randoms; the reply must
  // open with this phone's key, which proves it is the paired Pi.
  private async hello(): Promise<Session> {
    const id = this.opts.phoneId;
    const np = randomBytes(32);
    const eph = newPhoneKeys();
    const box = seal(this.key, utf8('hello'), utf8(LABEL.hello), utf8(id), np, eph.publicKey);
    const body = JSON.stringify({ id, n: b64encode(np), e: b64encode(eph.publicKey), box: b64encode(box) });
    const res = await post(this.opts.fetch, this.opts.hub + '/api/s/hello', body, 'application/json', this.timeout());
    const text = await res.text();
    if (res.status === 401) throw new SecureHubError('phone_removed', 'this phone is no longer paired with this home', 401);
    if (res.status !== 200) throw httpError(res.status, text);
    let sid: Uint8Array, nh: Uint8Array, he: Uint8Array, dh: Uint8Array;
    try {
      const out = JSON.parse(text);
      sid = b64decode(out.sid);
      nh = b64decode(out.n);
      he = b64decode(out.e);
      open(this.key, b64decode(out.box), utf8(LABEL.helloOK), utf8(id), np, eph.publicKey, sid, nh, he);
      dh = x25519.getSharedSecret(eph.secretKey, he);
    } catch {
      throw new SecureHubError('bad_reply', 'the Pi did not prove its key');
    }
    const key = hkdf(sha256, concat(this.key, dh), concat(np, nh), concat(utf8(LABEL.session), sid, eph.publicKey, he), 32);
    this.session = { sid, key, seq: 0 };
    return this.session;
  }
}

/**
 * A camera frame or snapshot as a data: URI, for <Image source={{ uri }} />.
 * Read the camera with request('GET', '/api/camera.jpg') a few times a second:
 * the MJPEG stream does not go through the encrypted channel.
 */
export function imageDataURI(r: SecureReply): string {
  const url = b64encode(r.body);
  const std = url.replace(/-/g, '+').replace(/_/g, '/') + '='.repeat((4 - (url.length % 4)) % 4);
  return 'data:' + (r.contentType || 'image/jpeg') + ';base64,' + std;
}

/** Opens the sealed stream frame by frame, in order: one missing or changed frame throws. */
export class StreamDecoder {
  private buf = '';
  private n = 0;

  constructor(
    private readonly key: Uint8Array,
    private readonly sid: Uint8Array,
    private readonly seq: number,
  ) {}

  push(chunk: string): StreamMessage[] {
    this.buf += chunk;
    const out: StreamMessage[] = [];
    let cut: number;
    while ((cut = this.buf.indexOf('\n\n')) >= 0) {
      const block = this.buf.slice(0, cut);
      this.buf = this.buf.slice(cut + 2);
      for (const line of block.split('\n')) {
        if (!line.startsWith('data: ')) continue; // "retry:" and blank lines
        this.n++;
        let plain: string;
        try {
          plain = fromUtf8(open(this.key, b64decode(line.slice(6)), utf8(LABEL.sse), this.sid, u64(this.seq), u64(this.n)));
        } catch {
          throw new SecureHubError('bad_reply', 'a stream frame did not open: reconnect');
        }
        const msg = parseSSE(plain);
        if (msg) out.push(msg);
      }
    }
    return out;
  }
}

function parseSSE(text: string): StreamMessage | null {
  let event = 'message';
  const data: string[] = [];
  for (const line of text.split('\n')) {
    if (line.startsWith('event: ')) event = line.slice(7);
    else if (line.startsWith('data: ')) data.push(line.slice(6));
  }
  if (data.length === 0) return null;
  try {
    return { event, data: JSON.parse(data.join('\n')) };
  } catch {
    return { event, data: data.join('\n') };
  }
}

function reply(pt: Uint8Array): SecureReply {
  if (pt.length < 4) throw new SecureHubError('bad_reply', 'a reply did not open');
  const n = ((pt[0] << 24) | (pt[1] << 16) | (pt[2] << 8) | pt[3]) >>> 0;
  let head: { s?: number; t?: string };
  try {
    head = JSON.parse(fromUtf8(pt.subarray(4, 4 + n)));
  } catch {
    throw new SecureHubError('bad_reply', 'a reply did not open');
  }
  const body = pt.slice(4 + n);
  return {
    status: Number(head.s ?? 0),
    contentType: String(head.t ?? ''),
    body,
    text() {
      return fromUtf8(body);
    },
    json<T>() {
      return JSON.parse(fromUtf8(body)) as T;
    },
  };
}

// ------------------------------------------------------------------ transport

async function post(fetchImpl: FetchLike | undefined, url: string, body: string, type: string, timeoutMs: number) {
  const f: FetchLike = fetchImpl ?? (globalThis.fetch as unknown as FetchLike);
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), timeoutMs);
  try {
    return await f(url, { method: 'POST', headers: { 'Content-Type': type, 'X-Smarthome': '1' }, body, signal: ctrl.signal });
  } catch (e) {
    throw asNetworkError(e);
  } finally {
    clearTimeout(timer);
  }
}

function asNetworkError(e: unknown): SecureHubError {
  return e instanceof SecureHubError ? e : new SecureHubError('network', 'the hub did not answer');
}

function apiCodeOf(text: string): string {
  try {
    return String(JSON.parse(text)?.error?.code ?? '');
  } catch {
    return '';
  }
}

function apiMessage(text: string, fallback: string): string {
  try {
    return String(JSON.parse(text)?.error?.message ?? fallback);
  } catch {
    return fallback;
  }
}

function httpError(status: number, text: string): SecureHubError {
  return new SecureHubError('http', apiMessage(text, 'the hub answered ' + status), status, apiCodeOf(text));
}

// ------------------------------------------------------------------ crypto

function seal(key: Uint8Array, plaintext: Uint8Array, ...aad: Uint8Array[]): Uint8Array {
  const nonce = randomBytes(NONCE);
  return concat(nonce, xchacha20poly1305(key, nonce, concat(...aad)).encrypt(plaintext));
}

function open(key: Uint8Array, box: Uint8Array, ...aad: Uint8Array[]): Uint8Array {
  if (box.length < NONCE + 16) throw new SecureHubError('bad_reply', 'a reply did not open');
  try {
    return xchacha20poly1305(key, box.subarray(0, NONCE), concat(...aad)).decrypt(box.subarray(NONCE));
  } catch {
    throw new SecureHubError('bad_reply', 'a reply did not open');
  }
}

function randomBytes(n: number): Uint8Array {
  const c = (globalThis as { crypto?: { getRandomValues?: (a: Uint8Array) => Uint8Array } }).crypto;
  if (!c?.getRandomValues) {
    throw new Error("no secure randomness: import 'react-native-get-random-values' first in the app's entry file");
  }
  return c.getRandomValues(new Uint8Array(n));
}

function u64(v: number): Uint8Array {
  const out = new Uint8Array(8);
  const hi = Math.floor(v / 2 ** 32);
  const lo = v >>> 0;
  out[0] = hi >>> 24;
  out[1] = (hi >>> 16) & 255;
  out[2] = (hi >>> 8) & 255;
  out[3] = hi & 255;
  out[4] = lo >>> 24;
  out[5] = (lo >>> 16) & 255;
  out[6] = (lo >>> 8) & 255;
  out[7] = lo & 255;
  return out;
}

function concat(...parts: Uint8Array[]): Uint8Array {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let at = 0;
  for (const p of parts) {
    out.set(p, at);
    at += p.length;
  }
  return out;
}

// UTF-8 and base64url by hand: Hermes does not always have TextDecoder or atob.
export function utf8(text: string): Uint8Array {
  const out: number[] = [];
  for (const ch of text) {
    let c = ch.codePointAt(0)!;
    if (c >= 0xd800 && c <= 0xdfff) c = 0xfffd;
    if (c < 0x80) out.push(c);
    else if (c < 0x800) out.push(0xc0 | (c >> 6), 0x80 | (c & 63));
    else if (c < 0x10000) out.push(0xe0 | (c >> 12), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63));
    else out.push(0xf0 | (c >> 18), 0x80 | ((c >> 12) & 63), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63));
  }
  return Uint8Array.from(out);
}

// The WHATWG decoder: each broken sequence becomes one U+FFFD.
export function fromUtf8(bytes: Uint8Array): string {
  let s = '';
  let cp = 0;
  let needed = 0;
  let seen = 0;
  let lower = 0x80;
  let upper = 0xbf;
  for (let i = 0; i < bytes.length; i++) {
    const b = bytes[i];
    if (needed === 0) {
      if (b <= 0x7f) {
        s += String.fromCharCode(b);
      } else if (b >= 0xc2 && b <= 0xdf) {
        needed = 1;
        cp = b & 0x1f;
      } else if (b >= 0xe0 && b <= 0xef) {
        if (b === 0xe0) lower = 0xa0;
        if (b === 0xed) upper = 0x9f;
        needed = 2;
        cp = b & 0xf;
      } else if (b >= 0xf0 && b <= 0xf4) {
        if (b === 0xf0) lower = 0x90;
        if (b === 0xf4) upper = 0x8f;
        needed = 3;
        cp = b & 7;
      } else {
        s += '\ufffd';
      }
      continue;
    }
    if (b < lower || b > upper) {
      cp = needed = seen = 0;
      lower = 0x80;
      upper = 0xbf;
      s += '\ufffd';
      i--; // this byte starts afresh
      continue;
    }
    lower = 0x80;
    upper = 0xbf;
    cp = (cp << 6) | (b & 0x3f);
    if (++seen === needed) {
      s += String.fromCodePoint(cp);
      cp = needed = seen = 0;
    }
  }
  return needed ? s + '\ufffd' : s;
}

const B64 = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_';

export function b64encode(bytes: Uint8Array): string {
  let s = '';
  for (let i = 0; i < bytes.length; i += 3) {
    const n = (bytes[i] << 16) | ((bytes[i + 1] ?? 0) << 8) | (bytes[i + 2] ?? 0);
    s += B64[(n >> 18) & 63] + B64[(n >> 12) & 63];
    if (i + 1 < bytes.length) s += B64[(n >> 6) & 63];
    if (i + 2 < bytes.length) s += B64[n & 63];
  }
  return s;
}

export function b64decode(text: string): Uint8Array {
  if (typeof text !== 'string' || !/^[A-Za-z0-9_-]*$/.test(text) || text.length % 4 === 1) {
    throw new SecureHubError('bad_reply', 'not base64url');
  }
  const out = new Uint8Array(Math.floor((text.length * 3) / 4));
  let at = 0;
  for (let i = 0; i < text.length; i += 4) {
    const n =
      (B64.indexOf(text[i]) << 18) |
      (B64.indexOf(text[i + 1]) << 12) |
      ((i + 2 < text.length ? B64.indexOf(text[i + 2]) : 0) << 6) |
      (i + 3 < text.length ? B64.indexOf(text[i + 3]) : 0);
    out[at++] = (n >> 16) & 255;
    if (i + 2 < text.length) out[at++] = (n >> 8) & 255;
    if (i + 3 < text.length) out[at++] = n & 255;
  }
  return out;
}

function b64decodeOr(text: string): Uint8Array {
  try {
    return b64decode(text.trim());
  } catch {
    throw new SecureHubError('bad_reply', 'a reply did not open');
  }
}
