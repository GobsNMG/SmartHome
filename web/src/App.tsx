import { Suspense, lazy, useCallback, useEffect, useRef, useState } from "react";
import { useGSAP } from "@gsap/react";
import { gsap } from "gsap";
import {
  ArrowUpRight, Bell, Building2, Cctv, Flame, House, Lightbulb, LogOut, Luggage, Moon, Power, ScrollText, Shield, Siren, Sun, ThermometerSun, Users, Zap,
} from "lucide-react";

import { Dialog, GlassDock, studioPhoto, useNavigationReducedMotion, type DockItem } from "@/components/ui/glassy-dashboard";
import { ActionsProvider, useActions } from "@/components/smart-home/actions";
import { AwayView } from "@/components/smart-home/away-view";
import { BuildingWarning } from "@/components/smart-home/building-link";
import { BuildingView } from "@/components/smart-home/building-view";
import { CameraView } from "@/components/smart-home/camera-view";
import { ConnectView } from "@/components/smart-home/connect-view";
import { DevicesView } from "@/components/smart-home/devices-view";
import { HomeView } from "@/components/smart-home/home-view";
import { LogView } from "@/components/smart-home/log-view";
import { AuthImg, Pager, Status, ViewHead } from "@/components/smart-home/parts";
import { SecurityView } from "@/components/smart-home/security-view";
import { LockButton, useTouchLock } from "@/components/smart-home/touch-lock";
import { UsersView } from "@/components/smart-home/users-view";
import { WeatherStrip } from "@/components/smart-home/weather-strip";
import "@/components/smart-home/smart-home.css";
import { useDragScroll } from "@/lib/drag-scroll";
import {
  AuthProvider, KIOSK_SESSION, ON_PI, api, fetchHealth, fmtClock, fmtTime, hasKioskSession, linkTrouble, openKioskSession, setActiveCredential,
  signInWithPIN, snapshotURL, useHub, useNow,
  type BuildingState, type Credential, type HealthResponse, type HubEvent, type HubState,
} from "@/lib/hub";
import { useKiosk, usePages } from "@/lib/kiosk";

gsap.registerPlugin(useGSAP);

// Loaded when it is first opened: the charts weigh as much as the rest of the page.
const EnergyView = lazy(() => import("@/components/smart-home/energy-view"));

const VIEWS = [
  { id: "home", label: "Home", short: "Home", icon: House },
  { id: "security", label: "Security", short: "Security", icon: Shield },
  { id: "devices", label: "Devices", short: "Devices", icon: Lightbulb },
  { id: "away", label: "Away", short: "Away", icon: Luggage },
  { id: "energy", label: "Energy", short: "Energy", icon: Zap },
  { id: "camera", label: "Camera", short: "Camera", icon: Cctv },
  { id: "users", label: "Users", short: "Users", icon: Users },
  { id: "log", label: "Activity log", short: "Log", icon: ScrollText },
] as const;

type ViewId = (typeof VIEWS)[number]["id"];

// The address can open a view directly, e.g. http://127.0.0.1:8080/#camera
// (#appliances is the old name of #devices).
function routeFromHash(): ViewId {
  const id = location.hash.slice(1);
  return VIEWS.find((v) => v.id === id)?.id ?? (id === "appliances" ? "devices" : "home");
}

// On the Pi's own screen (ON_PI: kiosk.sh opens the page on loopback) the
// page signs in by itself, keeps its history one page long and offers to
// close the app.

/**
 * The one-time secret kiosk.sh put in the address (#kiosk-bootstrap=…), taken
 * out of it before anything else reads the address.
 */
function takeBootstrap(): string | null {
  const prefix = "#kiosk-bootstrap=";
  if (!location.hash.startsWith(prefix)) return null;
  const secret = location.hash.slice(prefix.length);
  history.replaceState(null, "", location.pathname + location.search);
  return secret || null;
}

/**
 * The Pi's screen signs in by itself, once per load: with the secret, or with
 * the session cookie it already holds (a reload, a hub restart). Resolves to
 * null when signed in, else to why not ("" when there was nothing to try).
 */
async function signInOnThePi(secret: string | null): Promise<string | null> {
  let failed = "";
  if (secret) {
    try {
      await openKioskSession(secret);
      return null;
    } catch (e) {
      failed = `The Pi's screen could not sign in by itself: ${e instanceof Error ? e.message : String(e)}`;
    }
  }
  try {
    if (await hasKioskSession()) return null;
  } catch { /* the hub is not answering yet: the connect screen says so */ }
  return failed;
}

const kioskSignIn = ON_PI ? signInOnThePi(takeBootstrap()) : null;

type Theme = "light" | "dark";

function initialTheme(): Theme {
  try {
    const saved = localStorage.getItem("sh-theme");
    if (saved === "light" || saved === "dark") return saved;
  } catch { /* no storage: follow the system */ }
  return matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
}

/**
 * The page is the Glassy Dashboard frame: the photo behind frosted glass, a
 * top bar, a dock and the stage that shows one view at a time. Its colours
 * are custom properties of .gd-app, so everything that draws (dialogs and
 * toasts included) lives inside it.
 *
 * Security: the Bearer token lives strictly in React state (RAM only) and is
 * never persisted to localStorage, sessionStorage, or URL query strings. The
 * Pi's own screen holds no token: its kiosk session is a cookie it cannot read.
 */
export default function App() {
  const [theme, setTheme] = useState<Theme>(initialTheme);
  // The kiosk's touchscreen arrives as a mouse: a finger drag must scroll.
  useDragScroll();
  const [credential, setCredential] = useState<Credential | null>(null);
  const [authError, setAuthError] = useState<string | null>(null);
  const [health, setHealth] = useState<HealthResponse | null>(null);
  // While the Pi's screen signs in by itself the connect form stays away.
  const [signingIn, setSigningIn] = useState(kioskSignIn !== null);
  // A home's hub, or a building's alarm hub: the health check says which.
  const [mode, setMode] = useState<"home" | "building" | null>(null);

  useEffect(() => {
    // shadcn/ui components read the theme from the root element.
    document.documentElement.classList.toggle("dark", theme === "dark");
  }, [theme]);

  useEffect(() => {
    if (credential && mode) return;
    let active = true;
    const poll = () => {
      fetchHealth()
        .then((h) => {
          if (!active) return;
          setHealth(h);
          setMode(h.mode === "building" ? "building" : "home");
        })
        .catch(() => { if (active) setHealth(null); });
    };
    poll();
    const timer = window.setInterval(poll, 5000);
    return () => {
      active = false;
      window.clearInterval(timer);
    };
  }, [credential, mode]);

  const toggleTheme = () => {
    const next = theme === "light" ? "dark" : "light";
    setTheme(next);
    try { localStorage.setItem("sh-theme", next); } catch { /* not kept */ }
  };

  const handleUnauthorized = useCallback((reason: string) => {
    setActiveCredential(null);
    setCredential(null);
    setAuthError(reason || "Session unauthorized — enter API token again");
  }, []);

  const handleDisconnect = useCallback(() => {
    setActiveCredential(null);
    setCredential(null);
    setAuthError(null);
  }, []);

  const handleSignedIn = useCallback(() => {
    setAuthError(null);
    setActiveCredential(KIOSK_SESSION, handleUnauthorized);
    setCredential(KIOSK_SESSION);
  }, [handleUnauthorized]);

  const handleConnected = useCallback((token: string) => {
    const next: Credential = { kind: "token", token };
    setAuthError(null);
    setActiveCredential(next, handleUnauthorized);
    setCredential(next);
  }, [handleUnauthorized]);

  useEffect(() => {
    if (!kioskSignIn) return;
    let live = true;
    void kioskSignIn.then((failed) => {
      if (!live) return;
      if (failed === null) {
        setActiveCredential(KIOSK_SESSION, handleUnauthorized);
        setCredential(KIOSK_SESSION);
      } else if (failed) {
        setAuthError(failed);
      }
      setSigningIn(false);
    });
    return () => { live = false; };
  }, [handleUnauthorized]);

  return (
    <div className="gd-app sh-app" data-theme={theme}>
      <img className="gd-background" src={studioPhoto} alt="" aria-hidden="true" fetchPriority="high" />
      {credential && mode === "building" ? (
        <AuthProvider credential={credential} onUnauthorized={handleUnauthorized}>
          <ActionsProvider>
            <BuildingScreen credential={credential} theme={theme} toggleTheme={toggleTheme} onUnauthorized={handleUnauthorized} />
          </ActionsProvider>
        </AuthProvider>
      ) : credential && mode ? (
        <AuthProvider credential={credential} onUnauthorized={handleUnauthorized}>
          <ActionsProvider>
            <SmartHome
              credential={credential}
              theme={theme}
              toggleTheme={toggleTheme}
              onDisconnect={handleDisconnect}
              onUnauthorized={handleUnauthorized}
            />
          </ActionsProvider>
        </AuthProvider>
      ) : (
        <div className="gd-surround">
          <header className="gd-top sh-top">
            <div className="gd-brand">
              <span className="gd-logo" aria-hidden="true">{mode === "building" ? <Building2 /> : <House />}</span>
              <div>
                <strong>{mode === "building" ? "Building" : "Smart Home"}</strong>
                <small>{mode === "building" ? "Alarm hub" : "Raspberry Pi hub"}</small>
              </div>
            </div>
            <div className="sh-chips" role="status" aria-label="Hub status">
              <Status tone={health?.backend_ok ? "teal" : "ink"}>
                {health?.backend_ok ? "Auth required" : "Connecting…"}
              </Status>
            </div>
            <div className="gd-top-actions">
              <Clock />
              <button type="button" className="gd-icon-button" title={theme === "light" ? "Dark theme" : "Light theme"}
                aria-label={theme === "light" ? "Switch to the dark theme" : "Switch to the light theme"} onClick={toggleTheme}>
                {theme === "light" ? <Moon aria-hidden="true" /> : <Sun aria-hidden="true" />}
              </button>
            </div>
          </header>
          <div className="gd-stage-wrap">
            <main className="gd-stage">
              <div className="gd-stage-scroll">
                <div className="gd-content">
                  {signingIn || (credential && !mode)
                    ? <ViewHead title="Smart Home" description="Signing in…" />
                    : mode === "building"
                      ? <PinSignIn initialError={authError} onSignedIn={handleSignedIn} />
                      : <ConnectView health={health} initialError={authError} onConnected={handleConnected} />}
                </div>
              </div>
            </main>
          </div>
          <footer className="gd-footer">
            <span>Smart Home Hub · everything stays on the Pi</span>
            <a href="https://unsplash.com/photos/e0oJLc5FYsg" target="_blank" rel="noreferrer">
              Photo by GoodLifeConstruction<ArrowUpRight aria-hidden="true" />
            </a>
          </footer>
        </div>
      )}
    </div>
  );
}

function SmartHome({
  credential,
  theme,
  toggleTheme,
  onDisconnect,
  onUnauthorized,
}: {
  credential: Credential;
  theme: Theme;
  toggleTheme: () => void;
  onDisconnect: () => void;
  onUnauthorized: (reason: string) => void;
}) {
  const { toast, run, askPIN } = useActions();
  // Closes the dashboard on the Pi's screen once the hub has checked the PIN,
  // which keeps passers-by off the desktop. Chromium lets a page close its own
  // window while that window's history is one page long, as select() keeps it.
  const closeApp = async () => {
    const pin = await askPIN("PIN to close the app");
    if (!pin) return;
    run(async () => {
      await api("/api/kiosk/close", { pin });
      window.close();
      await new Promise((done) => setTimeout(done, 500));
      throw new Error("The browser stayed open: close it with Alt+F4");
    });
  };
  const [unread, setUnread] = useState(0);
  const { state, events, connected } = useHub(
    credential,
    (e) => {
      toast(e.msg, true);
      setUnread((n) => n + 1);
    },
    onUnauthorized,
  );
  const { available, locked, lock, unlock } = useTouchLock(state);
  const pressLock = async () => {
    if (!locked) return lock();
    const pin = await askPIN("PIN to unlock touch");
    if (!pin) return;
    run(async () => {
      await api("/api/kiosk/unlock", { pin });
      unlock();
    });
  };
  const [view, setView] = useState<ViewId>(routeFromHash);
  const [alerts, setAlerts] = useState(false);
  const scroll = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  // On the Pi's own screen a view opens at once: animating it costs more than it gives.
  const kiosk = useKiosk();
  const reduced = useNavigationReducedMotion(!kiosk);
  const ready = !!state;

  const select = (next: ViewId) => {
    if (location.hash !== `#${next}`) {
      // On the Pi's screen the history stays one page long: there is no back
      // button there, and only then may the page close its own window.
      if (ON_PI) history.replaceState(null, "", `#${next}`);
      else history.pushState(null, "", `#${next}`);
    }
    setView(next);
  };
  useEffect(() => {
    const restore = () => setView(routeFromHash());
    addEventListener("popstate", restore);
    addEventListener("hashchange", restore);
    return () => {
      removeEventListener("popstate", restore);
      removeEventListener("hashchange", restore);
    };
  }, []);
  useEffect(() => {
    // A block, not an expression: scrollTo() returns a promise in new Chromium
    // and React would take it for the effect's clean-up function.
    scroll.current?.scrollTo({ top: 0 });
  }, [view]);

  // Panels rise into place when a view opens (and when the first state arrives).
  useGSAP(() => {
    const items = content.current?.querySelectorAll("[data-gd-enter]");
    if (reduced || !items?.length) return;
    // power4.out is the dashboard's one curve, cubic-bezier(.22, 1, .36, 1); the stagger stays under a quarter second.
    gsap.from(items, {
      y: 8, opacity: 0, stagger: Math.min(0.04, 0.24 / items.length), duration: 0.4, ease: "power4.out", clearProps: "transform,opacity",
    });
  }, { scope: content, dependencies: [view, ready, reduced], revertOnUpdate: true });

  const trouble = linkTrouble(state, connected);
  const online = connected && !!state?.link.online;
  const alarm = !!state && (!!state.security.intruder || state.security.gas_emergency || state.security.heat_alarm);
  const dock: DockItem<ViewId>[] = VIEWS.map((v) => ({ ...v, alert: v.id === "security" && alarm }));

  return (
    <>
      <div className="gd-surround">
        <header className="gd-top sh-top">
          <div className="gd-brand">
            <span className="gd-logo" aria-hidden="true"><House /></span>
            <div><strong>Smart Home</strong><small>{state?.sim ? "Simulator" : "Raspberry Pi hub"}</small></div>
          </div>
          {/* The weather, unless the figures below cannot be trusted. */}
          <div className="sh-chips">
            {trouble ? <span role="status"><Status tone={trouble.tone}>{trouble.text}</Status></span> : <WeatherStrip />}
          </div>
          <div className="gd-top-actions">
            <Clock />
            <button type="button" className="gd-icon-button" title={theme === "light" ? "Dark theme" : "Light theme"}
              aria-label={theme === "light" ? "Switch to the dark theme" : "Switch to the light theme"} inert={locked} onClick={toggleTheme}>
              {theme === "light" ? <Moon aria-hidden="true" /> : <Sun aria-hidden="true" />}
            </button>
            <button type="button" className="gd-icon-button gd-notices" aria-label={unread ? `Alerts, ${unread} new` : "Alerts"}
              inert={locked} onClick={() => { setUnread(0); setAlerts(true); }}>
              <Bell aria-hidden="true" />{unread > 0 && <i aria-hidden="true" />}
            </button>
            {credential.kind === "token" && (
              <button type="button" className="gd-icon-button" title="Disconnect session" aria-label="Disconnect session"
                inert={locked} onClick={onDisconnect}>
                <LogOut aria-hidden="true" />
              </button>
            )}
            {ON_PI && (
              <button type="button" className="gd-icon-button" title="Close the app" aria-label="Close the app" inert={locked} onClick={closeApp}>
                <Power aria-hidden="true" />
              </button>
            )}
            {available && <LockButton locked={locked} onPress={pressLock} />}
          </div>
        </header>

        <div className="gd-stage-wrap" inert={locked}>
          <GlassDock items={dock} active={view} side select={select} label="Rooms and tools" />
          <main className="gd-stage">
            <div className="gd-stage-scroll" ref={scroll}>
              <div className="gd-content" ref={content} key={view} data-view={view}>
                {state ? <View view={view} s={state} events={events} online={online} openLog={() => select("log")} /> : (
                  <ViewHead title="Smart Home" description={connected ? "Connecting to the hub…" : "The hub is offline — retrying…"} />
                )}
              </div>
            </div>
          </main>
          <GlassDock items={dock} active={view} select={select} label="Views" />
        </div>
        <footer className="gd-footer" inert={locked}>
          <span>Smart Home Hub · everything stays on the Pi</span>
          <a href="https://open-meteo.com/" target="_blank" rel="noreferrer">
            Weather by Open-Meteo<ArrowUpRight aria-hidden="true" />
          </a>
          <a href="https://unsplash.com/photos/e0oJLc5FYsg" target="_blank" rel="noreferrer">
            Photo by GoodLifeConstruction<ArrowUpRight aria-hidden="true" />
          </a>
        </footer>
      </div>

      {alerts && <AlertsDialog events={events} close={() => setAlerts(false)} openLog={() => { setAlerts(false); select("log"); }} />}
      <BuildingWarning link={state?.building} />
      <AlarmBanner banner={state?.banner ?? null} />
    </>
  );
}

/**
 * A building's alarm hub on its own computer: one view, every apartment by
 * floor. It signs in with the building's PIN and keeps no token.
 */
function BuildingScreen({ credential, theme, toggleTheme, onUnauthorized }: {
  credential: Credential;
  theme: Theme;
  toggleTheme: () => void;
  onUnauthorized: (reason: string) => void;
}) {
  const { toast } = useActions();
  const { state, events, connected } = useHub<BuildingState>(credential, (e) => toast(e.msg, true), onUnauthorized);
  const alarms = state?.apartments.filter((a) => a.fire || a.gas).length ?? 0;
  return (
    <div className="gd-surround">
      <header className="gd-top sh-top">
        <div className="gd-brand">
          <span className="gd-logo" aria-hidden="true"><Building2 /></span>
          <div><strong>{state?.name ?? "Building"}</strong><small>Alarm hub</small></div>
        </div>
        <div className="sh-chips" role="status" aria-label="Building status">
          <Status tone={connected ? "teal" : "ink"}>{connected ? "Live" : "Reconnecting…"}</Status>
          <Status tone={alarms ? "coral" : "teal"}>{alarms ? `${alarms} in alarm` : "No alarm"}</Status>
          <Status tone="ink">Encrypted channel only</Status>
        </div>
        <div className="gd-top-actions">
          <Clock />
          <button type="button" className="gd-icon-button" title={theme === "light" ? "Dark theme" : "Light theme"}
            aria-label={theme === "light" ? "Switch to the dark theme" : "Switch to the light theme"} onClick={toggleTheme}>
            {theme === "light" ? <Moon aria-hidden="true" /> : <Sun aria-hidden="true" />}
          </button>
        </div>
      </header>
      <div className="gd-stage-wrap">
        <main className="gd-stage">
          <div className="gd-stage-scroll">
            <div className="gd-content" data-view="building">
              {state ? <BuildingView s={state} events={events} /> : (
                <ViewHead title="Building" description={connected ? "Connecting…" : "The alarm hub is offline — retrying…"} />
              )}
            </div>
          </div>
        </main>
      </div>
      <footer className="gd-footer">
        <span>Building alarm hub · apartments speak to it over the encrypted channel only</span>
        <a href="https://unsplash.com/photos/e0oJLc5FYsg" target="_blank" rel="noreferrer">
          Photo by GoodLifeConstruction<ArrowUpRight aria-hidden="true" />
        </a>
      </footer>
    </div>
  );
}

/** The building's screen opens with the building's PIN, typed on this computer. */
function PinSignIn({ initialError, onSignedIn }: { initialError: string | null; onSignedIn: () => void }) {
  const [pin, setPin] = useState("");
  const [error, setError] = useState(initialError);
  const [busy, setBusy] = useState(false);
  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setBusy(true);
    try {
      await signInWithPIN(pin);
      onSignedIn();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setPin("");
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <ViewHead title="Building alarm hub" description="Sign in with the building's PIN. This screen opens on this computer only." />
      <section className="gd-panel sh-connect-wrap" data-gd-enter>
        <form className="sh-connect-form" onSubmit={submit} autoComplete="off">
          <label className="sh-connect-label" htmlFor="sh-bld-pin">PIN</label>
          <div className="sh-connect-field">
            <input id="sh-bld-pin" type="password" inputMode="numeric" autoFocus value={pin} onChange={(e) => setPin(e.target.value.replace(/\D/g, ""))} />
          </div>
          {error && <p className="sh-connect-error" role="alert">{error}</p>}
          <button type="submit" className="gd-primary" disabled={busy || pin.length < 4}>Sign in</button>
        </form>
      </section>
    </>
  );
}

function View({ view, s, events, online, openLog }: {
  view: ViewId; s: HubState; events: HubEvent[]; online: boolean; openLog: () => void;
}) {
  switch (view) {
    case "home": return <HomeView s={s} events={events} online={online} openLog={openLog} />;
    case "security": return <SecurityView s={s} />;
    case "devices": return <DevicesView s={s} />;
    case "away": return <AwayView s={s} />;
    case "energy": return (
      <Suspense fallback={<ViewHead title="Energy" description="Loading…" />}><EnergyView s={s} /></Suspense>
    );
    case "camera": return <CameraView s={s} events={events} />;
    case "users": return <UsersView s={s} />;
    case "log": return <LogView events={events} />;
  }
}

function Clock() {
  const now = useNow(1000);
  return <time className="sh-clock" dateTime={now.toISOString()}>{fmtClock(now)}</time>;
}

function AlertsDialog({ events, close, openLog }: { events: HubEvent[]; close: () => void; openLog: () => void }) {
  const { showSnapshot } = useActions();
  const pages = usePages(
    events.filter((e) => e.level === "alert").slice(0, 20),
    270, (e) => 48 + 20 * Math.ceil(e.msg.length / 50), // the kiosk's px: a row, and each line of its message
  );
  const list = pages.shown;
  return (
    <Dialog title="Alerts" close={close} className="sh-alerts-dialog">
      <div className="gd-quick-list">
        {list.map((e) => (
          <button type="button" key={e.id} onClick={() => (e.snapshot ? showSnapshot(e.snapshot, `${fmtTime(e.time)} · ${e.msg}`) : openLog())}>
            <Siren aria-hidden="true" />
            <div><strong>{e.msg}</strong><small>{fmtTime(e.time)} · {e.kind}{e.snapshot ? " · snapshot" : ""}</small></div>
          </button>
        ))}
        {list.length === 0 && <p className="gd-empty">No alerts</p>}
      </div>
      <div className="sh-dialog-foot">
        <Pager of={pages} label="Pages of alerts" />
        <button type="button" className="gd-secondary sh-dialog-action" onClick={openLog}>
          <ScrollText aria-hidden="true" />Open the activity log
        </button>
      </div>
    </Dialog>
  );
}

const ALARM_TITLES: Record<string, string> = { gas: "Gas emergency", heat: "High temperature" };

/**
 * Full-screen alarm. A modal <dialog> opened last sits above everything,
 * other dialogs included; only Acknowledge (or the hub clearing the alarm)
 * closes it.
 */
function AlarmBanner({ banner }: { banner: HubState["banner"] }) {
  const { run } = useActions();
  const ref = useRef<HTMLDialogElement>(null);
  const latest = useRef(banner);
  useEffect(() => {
    latest.current = banner;
    const d = ref.current;
    if (!d) return;
    if (banner && !d.open) d.showModal();
    else if (!banner && d.open) d.close();
  }, [banner]);
  const reopen = () => requestAnimationFrame(() => {
    if (latest.current && ref.current && !ref.current.open) ref.current.showModal();
  });
  const Icon = banner?.kind === "gas" ? Flame : banner?.kind === "heat" ? ThermometerSun : Siren;

  return (
    <dialog ref={ref} className="gd-dialog sh-alarm" data-kind={banner?.kind} aria-labelledby="sh-alarm-title"
      onCancel={(e) => e.preventDefault()} onClose={reopen}>
      {banner && (
        <section className="gd-dialog-inner">
          <span className="sh-alarm-icon" aria-hidden="true"><Icon /></span>
          <h2 id="sh-alarm-title">{ALARM_TITLES[banner.kind] ?? "Security alert"}</h2>
          <p className="sh-alarm-msg">{banner.msg}</p>
          {banner.snapshot && <AuthImg className="sh-alarm-snap" path={snapshotURL(banner.snapshot)} alt="Camera snapshot" />}
          <button type="button" className="gd-primary sh-ack" onClick={() => run(() => api("/api/security/ack"))}>Acknowledge</button>
        </section>
      )}
    </dialog>
  );
}
