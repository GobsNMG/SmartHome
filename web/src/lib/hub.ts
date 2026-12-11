import { createContext, createElement, useContext, useEffect, useRef, useState, type ReactNode } from "react";

import { MJPEGExtractor, SSEParser, parseApiError } from "./parsers";

// What the hub sends: GET /api/state and the "state" events of /api/stream
// (internal/hub/home.go State), plus GET /api/events and the "event" events
// (internal/events/events.go).
// Golden rule of the dashboard: a button only sends a request; what is shown
// always comes from the state the Arduino reports back through the hub.
//
// Security contract for SmartHome:
// - Bearer token lives exclusively in React / JS heap memory (never in
//   localStorage, sessionStorage, cookies, or URL query strings).
// - Every protected request (REST, SSE, MJPEG, snapshots) sends
//   "Authorization: Bearer <token>" (no loopback bypass, no ?token=).
// - The one exception is the Pi's own screen: it never holds the token. It
//   trades the one-time secret kiosk.sh gave it for an HttpOnly session
//   cookie the page cannot read, and the browser sends that cookie itself
//   (internal/api/kiosk_session.go).
// - Every state-changing POST also sends "X-Smarthome: 1" (CSRF guard).

export type Level = "info" | "warn" | "alert";
export type Tone = "teal" | "coral" | "ochre" | "ink";

export interface HealthResponse {
  status: string;
  /** "building": this hub is a building's alarm hub (internal/api/building.go). */
  mode?: "home" | "building";
  backend_ok: boolean;
  serial_connected: boolean;
  serial_online: boolean;
  timestamp: string;
}

export interface HubEvent {
  id: number;
  time: string;
  level: Level;
  kind: string;
  msg: string;
  snapshot?: string;
}

export interface Person { x: number; y: number; w: number; h: number; score: number; moving: boolean }

export interface Appliance {
  id: string;
  name: string;
  kind: "light" | "ac" | "heater" | "fan";
  room: string;
  on: boolean;
  level: number;
  target?: number;
  mode?: string;
  active: boolean;
  watts: number;
  inhibit?: string;
}

export interface Scene {
  id: string;
  name: string;
  icon: string;
  lead_min: number;
  actions: { id: string; on: boolean; level?: number; target?: number; mode?: string }[];
  planned: { arrive_at: string; start_at: string } | null;
}

export interface VacationMode { id: string; name: string; icon: string; min_temp: number | null; max_temp: number | null; arm: boolean }

export interface User { id: string; name: string; tag: string; enabled: boolean; last_seen?: string | null }

export interface HubState {
  link: {
    connected: boolean;
    online: boolean;
    seq: number;
    sig_mode: string;
    stats: {
      frames: number;
      bad_sig: number;
      replays: number;
      malformed: number;
      sensor_faults?: number;
      gaps: number;
      reboots: number;
    };
    last_raw?: string;
    error?: string;
  };
  sensors: {
    t: number | null;
    h: number | null;
    gas: number;
    gas_level: string;
    gas_alarm_below: number;
    pir: number;
    temp_level: string;
    temp_alarm_above: number;
  } | null;
  door: {
    known: boolean;
    relay: number;
    trigger: string;
    lockdown: number;
    want_lockdown: boolean;
    pending: { cmd: string; source: string; user?: string } | null;
    last_scan: { tag: string; name?: string; granted: boolean; at: string } | null;
  };
  security: {
    mode: "HOME" | "AWAY";
    armed: boolean;
    arm_in_s: number;
    intruder: { at: string; reason: string; snapshot?: string } | null;
    gas_emergency: boolean;
    heat_alarm: boolean;
    /** The hub has an admin PIN to check. */
    pin_set?: boolean;
  };
  appliances: Appliance[];
  power_w: number;
  users: User[];
  enroll: { name: string; until: string } | null;
  banner: { level: Level; kind: string; msg: string; at: string; snapshot?: string } | null;
  camera: { enabled: boolean; ok: boolean; error?: string; score: number; motion: boolean; fps: number };
  ai?: {
    enabled: boolean;
    ready: boolean;
    active: boolean;
    ok: boolean;
    model?: string;
    error?: string;
    infer_ms: number;
    persons: Person[] | null;
    age_ms: number;
  };
  sim: boolean;
  /** This home's name, and the phones paired with it (internal/api/phones.go). */
  home?: string;
  phones?: Phone[];
  /** The link to the building's alarm hub, and its warning (internal/api/buildinglink.go). */
  building?: BuildingLink;
  /** The mode that keeps the house while the family is away (internal/hub/vacation.go). */
  vacation?: {
    modes: VacationMode[];
    active: { mode: string; name: string; msg: string; doing: "heating" | "cooling" | "ventilating" | "holding" | "paused" } | null;
  } | null;
  /** The family's buttons that prepare the house (internal/hub/presets.go). */
  scenes?: Scene[] | null;
}

/** An alarm in another apartment, as the building tells it: the floor, never the apartment. */
export interface BuildingAlarm { kind: "fire" | "gas"; floor: number; since: string }

export interface BuildingLink {
  linked: boolean;
  building?: string;
  /** This apartment, as the building named it. */
  name?: string;
  floor: number;
  url?: string;
  online: boolean;
  error?: string;
  removed?: boolean;
  alarms: BuildingAlarm[];
  test: boolean;
}

/** An apartment on the building's screen. */
export interface Apartment {
  id: string;
  name: string;
  floor: number;
  linked: string;
  last_seen?: string;
  online: boolean;
  sim: boolean;
  gas?: string;
  fire?: string;
}

/** What a building's alarm hub shows on its screen (GET /api/state in building mode). */
export interface BuildingState {
  mode: "building";
  name: string;
  now: string;
  url?: string;
  apartments: Apartment[];
  test?: string;
  /** An alarm the screen has not acknowledged yet: it keeps sounding. */
  unacked: boolean;
}

export const floorName = (floor: number) => (floor === 0 ? "Ground floor" : `Floor ${floor}`);

/** encrypted: the phone talks over the encrypted channel, not with a token. */
export type Phone = { id: string; name: string; paired: string; last_seen: string; encrypted?: boolean };

/** The page runs on the Pi's own screen (kiosk.sh opens it on loopback). */
export const ON_PI = typeof location !== "undefined" && ["127.0.0.1", "localhost", "[::1]"].includes(location.hostname);

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;

  constructor(status: number, code: string, message: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
  }
}

// ------------------------------------------------------------------ in-memory session

/**
 * How the page proves who it is: the API token typed on the connect screen,
 * kept in memory only, or, on the Pi's own screen, its kiosk session cookie,
 * which the page never sees.
 */
export type Credential = { kind: "token"; token: string } | { kind: "kiosk" };

export const KIOSK_SESSION: Credential = { kind: "kiosk" };

/** The headers a credential adds: the token, or none (the browser sends the cookie). */
export function authHeaders(credential: Credential | null): Record<string, string> {
  return credential?.kind === "token" ? { Authorization: `Bearer ${credential.token}` } : {};
}

let activeCredential: Credential | null = null;
let unauthorizedCallback: ((reason: string) => void) | null = null;

/** Stores or clears the active credential strictly in process memory. */
export function setActiveCredential(credential: Credential | null, onUnauthorized?: (reason: string) => void) {
  activeCredential = credential;
  unauthorizedCallback = onUnauthorized ?? null;
}

interface AuthSession {
  credential: Credential;
  onUnauthorized: (reason: string) => void;
}

const AuthContext = createContext<AuthSession | null>(null);

export function AuthProvider({
  credential,
  onUnauthorized,
  children,
}: {
  credential: Credential;
  onUnauthorized: (reason: string) => void;
  children: ReactNode;
}) {
  // Synchronize synchronously during render and clean up on unmount.
  setActiveCredential(credential, onUnauthorized);
  useEffect(() => {
    setActiveCredential(credential, onUnauthorized);
    return () => {
      if (activeCredential === credential) setActiveCredential(null);
    };
  }, [credential, onUnauthorized]);

  return createElement(AuthContext.Provider, { value: { credential, onUnauthorized } }, children);
}

export function useAuthSession(): AuthSession {
  const ctx = useContext(AuthContext);
  if (!ctx) throw new Error("useAuthSession outside AuthProvider");
  return ctx;
}

const DEFAULT_TIMEOUT_MS = 10_000;
const HEARTBEAT_WATCHDOG_MS = 40_000;

function withTimeout(signal: AbortSignal | undefined, timeoutMs: number): { signal: AbortSignal; cleanup: () => void } {
  const ctrl = new AbortController();
  const timer = window.setTimeout(() => ctrl.abort(new Error("request timeout")), timeoutMs);
  const onAbort = () => ctrl.abort(signal?.reason);
  if (signal) {
    if (signal.aborted) ctrl.abort(signal.reason);
    else signal.addEventListener("abort", onAbort, { once: true });
  }
  return {
    signal: ctrl.signal,
    cleanup: () => {
      window.clearTimeout(timer);
      signal?.removeEventListener("abort", onAbort);
    },
  };
}

/** Public health check (GET /api/health — no secrets, no auth required). */
export async function fetchHealth(signal?: AbortSignal): Promise<HealthResponse> {
  const { signal: combined, cleanup } = withTimeout(signal, DEFAULT_TIMEOUT_MS);
  try {
    const r = await fetch("/api/health", { method: "GET", headers: { Accept: "application/json" }, cache: "no-store", signal: combined });
    const text = await r.text();
    if (!r.ok) {
      const err = parseApiError(r.status, r.statusText, text);
      throw new ApiError(r.status, err.code, err.message);
    }
    return JSON.parse(text) as HealthResponse;
  } finally {
    cleanup();
  }
}

/** Validates a candidate Bearer token against GET /api/state without persisting it. */
export async function verifyToken(token: string, signal?: AbortSignal): Promise<HubState> {
  const { signal: combined, cleanup } = withTimeout(signal, DEFAULT_TIMEOUT_MS);
  try {
    const r = await fetch("/api/state", {
      method: "GET",
      headers: { Accept: "application/json", Authorization: `Bearer ${token}` },
      cache: "no-store",
      signal: combined,
    });
    const text = await r.text();
    if (!r.ok) {
      const err = parseApiError(r.status, r.statusText, text);
      throw new ApiError(r.status, err.code, err.message);
    }
    return JSON.parse(text) as HubState;
  } finally {
    cleanup();
  }
}

/**
 * The Pi's screen trades the one-time secret kiosk.sh put in its address for
 * its session cookie (POST /api/auth/kiosk-session, from the Pi only).
 */
export async function openKioskSession(bootstrap: string): Promise<void> {
  const { signal, cleanup } = withTimeout(undefined, DEFAULT_TIMEOUT_MS);
  try {
    const r = await fetch("/api/auth/kiosk-session", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Smarthome": "1" },
      body: JSON.stringify({ bootstrap }),
      cache: "no-store",
      signal,
    });
    if (!r.ok) {
      const err = parseApiError(r.status, r.statusText, await r.text().catch(() => ""));
      throw new ApiError(r.status, err.code, err.message);
    }
  } finally {
    cleanup();
  }
}

/** The building's screen signs in with the building's PIN (from its own computer only). */
export async function signInWithPIN(pin: string): Promise<void> {
  const { signal, cleanup } = withTimeout(undefined, DEFAULT_TIMEOUT_MS);
  try {
    const r = await fetch("/api/auth/pin-session", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Smarthome": "1" },
      body: JSON.stringify({ pin }),
      cache: "no-store",
      signal,
    });
    if (!r.ok) {
      const err = parseApiError(r.status, r.statusText, await r.text().catch(() => ""));
      throw new ApiError(r.status, err.code, err.message);
    }
  } finally {
    cleanup();
  }
}

/** Whether this browser already holds a live kiosk session (a reload, a hub restart). */
export async function hasKioskSession(): Promise<boolean> {
  const { signal, cleanup } = withTimeout(undefined, DEFAULT_TIMEOUT_MS);
  try {
    const r = await fetch("/api/state", { method: "GET", headers: { Accept: "application/json" }, cache: "no-store", signal });
    return r.ok;
  } finally {
    cleanup();
  }
}

/** POST an action. Every action carries its credential + the CSRF header X-Smarthome: 1. */
export async function api<T = { ok: boolean }>(path: string, body: object = {}): Promise<T> {
  const credential = activeCredential;
  if (!credential) {
    throw new ApiError(401, "unauthorized", "Not authenticated — connect with API token first");
  }
  const { signal, cleanup } = withTimeout(undefined, DEFAULT_TIMEOUT_MS);
  try {
    const r = await fetch(path, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "X-Smarthome": "1",
        ...authHeaders(credential),
      },
      body: JSON.stringify(body),
      cache: "no-store",
      signal,
    });
    const text = await r.text();
    if (!r.ok) {
      const err = parseApiError(r.status, r.statusText, text);
      if (r.status === 401) {
        unauthorizedCallback?.(err.message || "Session unauthorized");
      }
      throw new ApiError(r.status, err.code, err.message);
    }
    return (text.trim() ? JSON.parse(text) : { ok: true }) as T;
  } finally {
    cleanup();
  }
}

// ------------------------------------------------------------------ energy

export type EnergyRange = "today" | "7d" | "30d";

/** An amount of electricity and what it is worth. */
export interface Amount { kwh: number; ron: number }

export interface EnergyTotals {
  produced: Amount;
  used: Amount;
  /** Produced less used: negative came from the grid. */
  balance: Amount;
  price: number;
}

/** GET /api/energy (internal/energy/energy.go Report). */
export interface EnergyReport {
  range: EnergyRange;
  at: string;
  now: { solar_w: number; house_w: number; price: number };
  /** Hours of today, or full days up to yesterday. Hours to come have only a price. */
  points: { t: string; produced?: Amount; used?: Amount; price: number; partial?: boolean }[];
  total: EnergyTotals;
  previous: EnergyTotals;
  price_source: "market" | "simulated" | "mixed";
  rate_date?: string;
  panels_kwp: number;
  simulated: boolean;
}

/**
 * GET of a report, asked again every so often (every(report) ms, null before
 * the first one) and when path or again changes. The last report stays while
 * the next one loads.
 */
function useReport<T>(path: string, every: (last: T | null) => number, again?: unknown) {
  const { credential, onUnauthorized } = useAuthSession();
  const [report, setReport] = useState<T | null>(null);
  const [error, setError] = useState<string | null>(null);
  const latest = useRef({ onUnauthorized, every });
  useEffect(() => { latest.current = { onUnauthorized, every }; });

  useEffect(() => {
    const stop = new AbortController();
    let timer = 0;
    let last: T | null = null;
    const load = async () => {
      const { signal, cleanup } = withTimeout(stop.signal, DEFAULT_TIMEOUT_MS);
      try {
        const r = await fetch(path, { headers: authHeaders(credential), cache: "no-store", signal });
        const text = await r.text();
        if (!r.ok) {
          const err = parseApiError(r.status, r.statusText, text);
          if (r.status === 401) latest.current.onUnauthorized(err.message);
          throw new ApiError(r.status, err.code, err.message);
        }
        if (stop.signal.aborted) return;
        last = JSON.parse(text) as T;
        setReport(last);
        setError(null);
      } catch (e) {
        if (!stop.signal.aborted) setError(e instanceof Error ? e.message : String(e));
      } finally {
        cleanup();
        if (!stop.signal.aborted) timer = window.setTimeout(load, latest.current.every(last));
      }
    };
    void load();
    return () => {
      stop.abort();
      window.clearTimeout(timer);
    };
  }, [credential, path, again]);

  return { report, error };
}

/**
 * The energy report of a range, asked again every 15 s and when watts (the
 * appliances' draw) changes. The last report stays while the next one loads:
 * compare report.range with range.
 */
export function useEnergy(range: EnergyRange, watts: number) {
  return useReport<EnergyReport>(`/api/energy?range=${range}`, () => 15_000, watts);
}

// ----------------------------------------------------------------- weather

/** GET /api/weather (internal/weather Report). No now = no forecast. */
export interface WeatherReport {
  place: string;
  now?: WeatherHour;
  today?: { min: number; max: number };
}

export interface WeatherHour {
  t: string;
  temp: number;
  code: number;
  day: boolean;
  humidity: number;
  wind: number;
}

/** The forecast: the hub downloads it when first asked, so it comes a moment later. */
export function useWeather() {
  return useReport<WeatherReport>("/api/weather", (last) => (last?.now ? 60_000 : 5_000)).report;
}

export const snapshotURL = (name: string) => `/api/snapshots/${encodeURIComponent(name)}`;

/**
 * Fetches an authenticated image (e.g., /api/snapshots/{name}) with the
 * page's credential and returns a managed Blob Object URL.
 * Always revokes every created Object URL on replacement, error, or unmount.
 */
export function useAuthImage(path: string | null | undefined) {
  const { credential, onUnauthorized } = useAuthSession();
  const [url, setUrl] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);
  const unauthRef = useRef(onUnauthorized);
  useEffect(() => { unauthRef.current = onUnauthorized; });

  useEffect(() => {
    if (!path) {
      setUrl(null);
      setFailed(false);
      return;
    }
    let cancelled = false;
    let objectUrl: string | null = null;
    const ctrl = new AbortController();
    const { signal, cleanup } = withTimeout(ctrl.signal, DEFAULT_TIMEOUT_MS);
    setFailed(false);

    fetch(path, {
      method: "GET",
      headers: { ...authHeaders(credential), Accept: "image/jpeg" },
      cache: "no-store",
      signal,
    })
      .then(async (r) => {
        if (!r.ok) {
          const text = await r.text().catch(() => "");
          const err = parseApiError(r.status, r.statusText, text);
          if (r.status === 401) unauthRef.current(err.message);
          throw new ApiError(r.status, err.code, err.message);
        }
        return r.blob();
      })
      .then((blob) => {
        if (cancelled) return;
        objectUrl = URL.createObjectURL(blob);
        setUrl(objectUrl);
      })
      .catch(() => {
        if (!cancelled) {
          setUrl(null);
          setFailed(true);
        }
      })
      .finally(cleanup);

    return () => {
      cancelled = true;
      ctrl.abort();
      if (objectUrl) {
        URL.revokeObjectURL(objectUrl);
        objectUrl = null;
      }
      setUrl(null);
    };
  }, [path, credential]);

  return { url, failed };
}

/**
 * Streams GET /api/camera.mjpg with the page's credential and invokes onFrame
 * for each complete JPEG frame as a Blob. Callers must revoke every Object URL
 * they create from the emitted Blobs.
 */
export async function connectMJPEG(
  credential: Credential,
  onFrame: (blob: Blob) => void,
  signal: AbortSignal,
): Promise<void> {
  const res = await fetch("/api/camera.mjpg", {
    method: "GET",
    headers: {
      ...authHeaders(credential),
      Accept: "multipart/x-mixed-replace, image/jpeg",
    },
    cache: "no-store",
    signal,
  });
  if (!res.ok) {
    const text = await res.text().catch(() => "");
    const err = parseApiError(res.status, res.statusText, text);
    throw new ApiError(res.status, err.code, err.message);
  }
  if (!res.body) {
    throw new Error("MJPEG stream body unavailable");
  }

  const reader = res.body.getReader();
  const extractor = new MJPEGExtractor();
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      if (!value) continue;
      for (const frameBytes of extractor.feed(value)) {
        const copy = new Uint8Array(frameBytes.byteLength);
        copy.set(frameBytes);
        onFrame(new Blob([copy], { type: "image/jpeg" }));
      }
    }
  } finally {
    reader.releaseLock();
  }
}

/**
 * Live state from the hub: the last 300 events first, then the SSE stream
 * opened via fetch() + ReadableStream with the page's credential.
 * The stream starts with the version of the dashboard files the hub serves;
 * when it reconnects to a hub with other files (an update), the page reloads
 * itself, since the kiosk has no address bar and often no keyboard.
 */
export function useHub<S = HubState>(
  credential: Credential,
  onAlert?: (e: HubEvent) => void,
  onUnauthorized?: (reason: string) => void,
) {
  const [state, setState] = useState<S | null>(null);
  const [events, setEvents] = useState<HubEvent[]>([]);
  const [connected, setConnected] = useState(true);
  const alert = useRef(onAlert);
  const unauth = useRef(onUnauthorized);
  useEffect(() => { alert.current = onAlert; });
  useEffect(() => { unauth.current = onUnauthorized; });

  useEffect(() => {
    let closed = false;
    let version = "";
    let newest = 0;
    let backoffMs = 1000;
    let retryTimer = 0;
    let watchdogTimer = 0;
    let streamCtrl: AbortController | null = null;
    const initCtrl = new AbortController();

    const clearTimers = () => {
      window.clearTimeout(retryTimer);
      window.clearTimeout(watchdogTimer);
    };

    const armWatchdog = (ctrl: AbortController) => {
      window.clearTimeout(watchdogTimer);
      watchdogTimer = window.setTimeout(() => {
        ctrl.abort(new Error("SSE heartbeat timeout"));
      }, HEARTBEAT_WATCHDOG_MS);
    };

    const scheduleReconnect = () => {
      if (closed) return;
      setConnected(false);
      const delay = backoffMs;
      backoffMs = Math.min(backoffMs * 2, 10_000);
      retryTimer = window.setTimeout(() => {
        if (!closed) void openStream();
      }, delay);
    };

    const openStream = async () => {
      if (closed) return;
      streamCtrl?.abort();
      const ctrl = new AbortController();
      streamCtrl = ctrl;
      armWatchdog(ctrl);

      try {
        const res = await fetch("/api/stream", {
          method: "GET",
          headers: {
            ...authHeaders(credential),
            Accept: "text/event-stream",
          },
          cache: "no-store",
          signal: ctrl.signal,
        });
        if (!res.ok) {
          const text = await res.text().catch(() => "");
          const err = parseApiError(res.status, res.statusText, text);
          if (res.status === 401) {
            closed = true;
            clearTimers();
            unauth.current?.(err.message || "Unauthorized");
            return;
          }
          throw new ApiError(res.status, err.code, err.message);
        }
        if (!res.body) throw new Error("SSE stream body unavailable");

        const reader = res.body.getReader();
        const decoder = new TextDecoder();
        const parser = new SSEParser();
        try {
          for (;;) {
            const { done, value } = await reader.read();
            if (done || closed) break;
            armWatchdog(ctrl);
            const chunk = decoder.decode(value, { stream: true });
            for (const msg of parser.feed(chunk)) {
              try {
                if (msg.event === "hello") {
                  const v = (JSON.parse(msg.data) as { web?: string }).web ?? "";
                  if (version && v && v !== version) {
                    location.reload();
                    return;
                  }
                  if (v) version = v;
                  backoffMs = 1000;
                } else if (msg.event === "state") {
                  setState(JSON.parse(msg.data) as S);
                  setConnected(true);
                  backoffMs = 1000;
                } else if (msg.event === "event") {
                  const e = JSON.parse(msg.data) as HubEvent;
                  if (e.id <= newest) continue;
                  newest = e.id;
                  setEvents((list) => [e, ...list].slice(0, 500));
                  if (e.level === "alert") alert.current?.(e);
                } else if (msg.event === "heartbeat") {
                  setConnected(true);
                }
              } catch {
                // Ignore malformed individual frame without dropping stream.
              }
            }
          }
        } finally {
          reader.releaseLock();
        }
      } catch (e) {
        if (closed) return;
        if (e instanceof ApiError && e.status === 401) {
          closed = true;
          clearTimers();
          unauth.current?.(e.message);
          return;
        }
      }
      window.clearTimeout(watchdogTimer);
      scheduleReconnect();
    };

    const { signal: initSignal, cleanup: initCleanup } = withTimeout(initCtrl.signal, DEFAULT_TIMEOUT_MS);
    fetch("/api/events?limit=300", {
      method: "GET",
      headers: { Accept: "application/json", ...authHeaders(credential) },
      cache: "no-store",
      signal: initSignal,
    })
      .then(async (r) => {
        if (r.status === 401) {
          const text = await r.text().catch(() => "");
          const err = parseApiError(r.status, r.statusText, text);
          closed = true;
          unauth.current?.(err.message);
          return null;
        }
        return r.ok ? (r.json() as Promise<HubEvent[]>) : null;
      })
      .then((list) => {
        if (closed || !Array.isArray(list)) return;
        newest = list[0]?.id ?? 0;
        setEvents(list);
      })
      .catch(() => {})
      .finally(() => {
        initCleanup();
        if (!closed) void openStream();
      });

    return () => {
      closed = true;
      clearTimers();
      initCtrl.abort();
      streamCtrl?.abort();
    };
  }, [credential]);

  return { state, events, connected };
}

/** A clock that re-renders its user every `ms`. */
export function useNow(ms = 1000) {
  const [now, setNow] = useState(() => new Date());
  useEffect(() => {
    const t = setInterval(() => setNow(new Date()), ms);
    return () => clearInterval(t);
  }, [ms]);
  return now;
}

// ------------------------------------------------------------------ views of the state

export const fmtTime = (iso: string) =>
  new Date(iso).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
export const fmtClock = (d: Date) => d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });

export const levelTone = (l: Level): Tone => (l === "alert" ? "coral" : l === "warn" ? "ochre" : "ink");

const cap = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

/** The Arduino's door triggers, in words. */
const TRIGGERS: Record<string, string> = {
  INIT: "start-up",
  AUTO_TIMEOUT: "auto-lock timer",
  DASHBOARD_UI: "dashboard",
  RFID_DETECTED: "RFID tag",
  RFID_GUARDIAN: "RFID access",
  RFID_BLOCKED: "RFID blocked",
  RFID_READ_FAILED: "RFID read failed",
  GAS_EMERGENCY: "gas emergency",
  LOCKDOWN: "lockdown",
  LOCKDOWN_CLEAR: "lockdown cleared",
  LOCKDOWN_REJECT: "unlock refused in lockdown",
  CMD_REJECTED: "command rejected",
};
const triggerText = (t: string) => TRIGGERS[t] ?? t.toLowerCase().replace(/_/g, " ").replace(/\brfid\b/g, "RFID");

/** What the AI person detection says right now: persons only from a fresh result. */
export function aiView(s: HubState) {
  const a = s.ai ?? { enabled: false, ready: false, active: false, ok: false, infer_ms: 0, persons: [], age_ms: -1 };
  const fresh = a.ok && a.age_ms >= 0 && a.age_ms < 2500;
  return { a, looking: a.ready && a.active && a.ok, persons: fresh ? a.persons ?? [] : [] };
}

export function doorView(s: HubState, now = Date.now()) {
  const d = s.door;
  const lockdown = d.lockdown === 1 || d.want_lockdown;
  if (!d.known) {
    return { state: "Unknown", sub: "No telemetry from the Arduino", tone: "ink" as Tone, lockdown, open: false, pending: false };
  }
  const open = d.relay === 1;
  let sub = `Last trigger: ${triggerText(d.trigger)} · relay ${d.relay}`;
  if (d.pending) sub = `${cap(d.pending.cmd.toLowerCase())} sent (${triggerText(d.pending.source)}${d.pending.user ? " · " + d.pending.user : ""}) — waiting for the Arduino…`;
  else if (d.last_scan && now - Date.parse(d.last_scan.at) < 8000) {
    sub = d.last_scan.granted ? `RFID: ${d.last_scan.name} — access granted` : `RFID ${d.last_scan.tag} — access denied`;
  }
  if (lockdown && d.lockdown !== 1) sub += " · lockdown not yet confirmed";
  const tone: Tone = lockdown && !open ? "coral" : open || d.pending ? "ochre" : "teal";
  return { state: (open ? "Unlocked" : "Locked") + (lockdown ? " · lockdown" : ""), sub, tone, lockdown, open, pending: !!d.pending };
}

export function modeView(s: HubState) {
  const sec = s.security;
  const away = sec.mode === "AWAY";
  const watch = s.ai?.ready ? "PIR and camera AI watching" : "PIR and camera watching";
  const tone: Tone = sec.intruder ? "coral" : away ? (sec.armed ? "teal" : "ochre") : "ink";
  return {
    away,
    state: away ? (sec.armed ? "Armed" : "Arming") : "At home",
    sub: away ? (sec.armed ? watch : `Leave now · ${sec.arm_in_s}s`) : "Intruder detection off",
    tone,
  };
}

/**
 * The beat of the link's dot. The sketch sends a frame every 250 ms; the dot
 * blinks once for every four of them, so it beats once a second while signed
 * frames keep coming and stops the moment they do.
 */
export const beat = (frames: number) => Math.floor(frames / 4);

/** What is wrong between the page, the hub and the Arduino; null while all is well. */
export function linkTrouble(s: HubState | null, connected: boolean): { text: string; tone: Tone } | null {
  if (!connected) return { text: "Hub offline, the figures are old", tone: "coral" };
  if (!s) return { text: "Connecting…", tone: "ink" };
  if (s.link.online) return null;
  return s.link.connected ? { text: "Arduino: no valid data", tone: "ochre" } : { text: "Arduino disconnected", tone: "coral" };
}

export function homeSummary(s: HubState) {
  if (s.banner) return s.banner.msg;
  const d = doorView(s);
  const m = modeView(s);
  const parts = [
    !s.door.known ? "Door state unknown" : d.lockdown ? "Lockdown on" : d.open ? "Door unlocked" : "Door locked",
    m.away ? (s.security.armed ? "Armed" : `Arming · ${s.security.arm_in_s}s`) : "At home",
  ];
  if (s.vacation?.active) parts.push(`Vacation (${s.vacation.active.name})`);
  if (s.sensors?.t != null) parts.push(`${s.sensors.t.toFixed(1)}°C inside`);
  return parts.join(" · ");
}

export function applianceState(x: Appliance) {
  if (x.inhibit) return "Blocked: " + x.inhibit;
  if (!x.on) return "Off";
  switch (x.kind) {
    case "ac": return x.active ? `${x.mode === "cool" ? "Cooling" : cap(x.mode ?? "on")} · ${Math.round(x.watts)} W` : "At setpoint · idle";
    case "heater": return x.active ? `Heating · ${Math.round(x.watts)} W` : "At setpoint · idle";
    case "light": return `${x.level}% · ${x.watts.toFixed(1)} W`;
    case "fan": return `Speed ${x.level} · ${Math.round(x.watts)} W`;
  }
  return "On";
}
