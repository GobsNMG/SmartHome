import { useEffect, useState, type ReactNode } from "react";
import { ChevronLeft, ChevronRight, Fan, Flame, House, Leaf, Lightbulb, Luggage, Minus, Moon, Plane, Plus, Snowflake, Sun, X, type LucideIcon } from "lucide-react";

import { Dialog, Panel } from "@/components/ui/glassy-dashboard";
import { api, useNow, type Appliance, type HubState, type Scene, type VacationMode } from "@/lib/hub";
import { usePages } from "@/lib/kiosk";
import { useActions } from "./actions";
import { Pager, ViewHead } from "./parts";

// The buttons that prepare the house and the vacation modes: started, planned
// and ended here, with their temperatures. They are made in the phone app.

const ICONS: Record<string, LucideIcon> = {
  home: House, flame: Flame, snowflake: Snowflake, sun: Sun, moon: Moon, lightbulb: Lightbulb, fan: Fan, leaf: Leaf, luggage: Luggage, plane: Plane,
};
const DAY = 24 * 60;

/** "18:30" today, otherwise "Sat 12 Dec, 18:30". */
function when(t: string | Date, now: Date) {
  const d = new Date(t);
  const clock = d.toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit" });
  if (d.toDateString() === now.toDateString()) return clock;
  return `${d.toLocaleDateString("en-GB", { weekday: "short", day: "numeric", month: "short" }).replace(",", "")}, ${clock}`;
}

function sceneText(s: Scene, appliances: Appliance[]) {
  return s.actions.map((a) => {
    const x = appliances.find((y) => y.id === a.id);
    const name = x?.name ?? a.id;
    if (!a.on) return `${name} off`;
    if (a.target != null) return `${name} ${a.target} °C`;
    if (a.level == null) return name;
    return x?.kind === "fan" ? `${name} speed ${a.level}` : `${name} ${a.level}%`;
  }).join(", ");
}

const modeText = (m: VacationMode) => [
  m.min_temp != null && `Heats below ${m.min_temp} °C`,
  m.max_temp != null && `Cools above ${m.max_temp} °C`,
].filter(Boolean).join(", ") || "No heating, no cooling";

export function AwayView({ s }: { s: HubState }) {
  const { run } = useActions();
  const now = useNow(1000);
  const [scene, setScene] = useState<Scene | null>(null);
  const [mode, setMode] = useState<VacationMode | null>(null);
  const active = s.vacation?.active;
  const scenes = usePages(s.scenes ?? [], 3);
  const modes = usePages(s.vacation?.modes ?? [], active ? 2 : 3);

  return (
    <>
      <ViewHead title="Away" description="Get the house ready before you arrive, or leave it on vacation" />
      <div className="sh-users sh-away">
        <Panel title="Get the house ready" subtitle="Now, or for your arrival"
          action={<Pager of={scenes} label="Pages of buttons" />}>
          <ul className="sh-user-list">
            {scenes.shown.map((x) => (
              <Row key={x.id} icon={x.icon} name={x.name} on={!!x.planned}
                text={x.planned ? `Ready ${when(x.planned.arrive_at, now)}, starts ${when(x.planned.start_at, now)}` : sceneText(x, s.appliances)}>
                {x.planned && (
                  <button type="button" className="gd-secondary" aria-label={`Cancel the plan for ${x.name}`}
                    onClick={() => run(() => api(`/api/scenes/${x.id}/cancel`), "Plan cancelled")}><X aria-hidden="true" /></button>
                )}
                <button type="button" className="gd-secondary" aria-label={`Start ${x.name}`} onClick={() => setScene(x)}>Start</button>
              </Row>
            ))}
          </ul>
          {!s.scenes?.length && <p className="gd-empty">No buttons yet. Make one in the phone app.</p>}
        </Panel>
        <Panel title={active ? `Vacation: ${active.name}` : "Vacation"} subtitle={active ? "The house is kept by itself" : "Safe from frost and heat while you are away"}
          action={<Pager of={modes} label="Pages of vacation modes" />}>
          {active && (
            <div className="sh-vacation-now" data-doing={active.doing} role="status">
              <p>{active.msg}</p>
              <EndVacation />
            </div>
          )}
          <ul className="sh-user-list">
            {modes.shown.map((m) => (
              <Row key={m.id} icon={m.icon} name={m.name} text={modeText(m)} on={active?.mode === m.id}>
                <button type="button" className="gd-secondary" aria-label={`${active?.mode === m.id ? "Edit" : "Start"} ${m.name}`} onClick={() => setMode(m)}>
                  {active?.mode === m.id ? "Edit" : active ? "Switch" : "Start"}
                </button>
              </Row>
            ))}
          </ul>
          {!s.vacation?.modes.length && <p className="gd-empty">No vacation modes yet. Make one in the phone app.</p>}
        </Panel>
      </div>
      {scene && <StartScene x={scene} s={s} close={() => setScene(null)} />}
      {mode && <StartVacation m={mode} s={s} close={() => setMode(null)} />}
    </>
  );
}

function Row({ icon, name, text, on, children }: { icon: string; name: string; text: string; on?: boolean; children: ReactNode }) {
  const Icon = ICONS[icon] ?? House;
  return (
    <li className="sh-user" data-on={on || undefined}>
      <Icon className="sh-row-icon" aria-hidden="true" />
      <div className="sh-who"><strong>{name}</strong><small>{text}</small></div>
      {children}
    </li>
  );
}

/** Minutes from now, as a time: quick choices, then steps. The hub gets the minutes. */
function Arrival({ minutes, change, quick, step, children }: {
  minutes: number; change: (minutes: number) => void; quick: [label: string, minutes: number][]; step: number; children?: ReactNode;
}) {
  const now = useNow(1000);
  return (
    <>
      <div className="gd-period sh-speeds" role="group" aria-label="When you arrive">
        {quick.map(([label, value]) => (
          <button type="button" key={label} aria-pressed={minutes === value} onClick={() => change(value)}>{label}</button>
        ))}
      </div>
      {minutes > 0 && (
        <div className="sh-arrival">
          <div className="sh-setpoint">
            <button type="button" className="gd-icon-button" aria-label="Earlier" disabled={minutes <= step} onClick={() => change(minutes - step)}>
              <Minus aria-hidden="true" />
            </button>
            <span className="sh-target" aria-live="polite">{when(new Date(now.getTime() + minutes * 60_000), now)}</span>
            <button type="button" className="gd-icon-button" aria-label="Later" onClick={() => change(minutes + step)}>
              <Plus aria-hidden="true" />
            </button>
          </div>
          {children}
        </div>
      )}
    </>
  );
}

/** A temperature in steps of half a degree; null = off. */
function Temperature({ label, value, lo, hi, change, toggle }: {
  label: string; value: number | null; lo: number; hi: number; change: (value: number) => void; toggle?: () => void;
}) {
  const step = (by: number) => change(Math.min(hi, Math.max(lo, (value ?? lo) + by)));
  return (
    <div className="sh-temp" role="group" aria-label={label}>
      <span>
        {label}
        {toggle && (
          <button type="button" className="sh-temp-toggle" aria-pressed={value !== null} aria-label={`${label}: turn ${value === null ? "on" : "off"}`} onClick={toggle}>
            {value === null ? "Off" : "On"}
          </button>
        )}
      </span>
      <div className="sh-setpoint">
        <button type="button" className="gd-icon-button" aria-label={`${label}: lower`} disabled={value === null || value <= lo} onClick={() => step(-0.5)}>
          <Minus aria-hidden="true" />
        </button>
        <span className="sh-target" aria-live="polite">{value === null ? "—" : `${value.toFixed(1)}°C`}</span>
        <button type="button" className="gd-icon-button" aria-label={`${label}: raise`} disabled={value === null || value >= hi} onClick={() => step(0.5)}>
          <Plus aria-hidden="true" />
        </button>
      </div>
    </div>
  );
}

/** What is changed here stays with the button: it is saved, then started. */
function StartScene({ x, s, close }: { x: Scene; s: HubState; close: () => void }) {
  const { run } = useActions();
  const [minutes, setMinutes] = useState(60);
  const [actions, setActions] = useState(x.actions);
  const save = async () => { if (actions !== x.actions) await api(`/api/scenes/${x.id}`, { ...x, actions }); };
  // Closed first: the outcome is a toast, which an open dialog would cover.
  const finish = (done: string, body?: object) => {
    close();
    run(async () => { await save(); if (body) await api(`/api/scenes/${x.id}/run`, body); }, done);
  };
  const warm = actions.filter((a) => a.on && a.target != null);
  return (
    <Dialog title={x.name} close={close} className="sh-away-dialog">
      <p>{sceneText({ ...x, actions: actions.filter((a) => !warm.includes(a)) }, s.appliances)}</p>
      {warm.length > 0 && (
        <div className="sh-temps">
          {warm.map((a) => {
            const it = s.appliances.find((y) => y.id === a.id);
            return (
              <Temperature key={a.id} label={it?.name ?? a.id} value={a.target!} lo={it?.kind === "heater" ? 5 : 16} hi={30}
                change={(target) => setActions((all) => all.map((b) => (b.id === a.id ? { ...b, target } : b)))} />
            );
          })}
        </div>
      )}
      <h3>We arrive at</h3>
      <Arrival minutes={minutes} change={setMinutes} step={15} quick={[["30 min", 30], ["1 h", 60], ["2 h", 120], ["4 h", 240]]} />
      <p>
        {x.lead_min > 0 ? `Starts ${x.lead_min} min before, or at once if that time has passed.` : "Starts when you arrive."}
        {s.vacation?.active && " This ends the vacation."}
      </p>
      <div className="sh-dialog-foot">
        {actions !== x.actions && <button type="button" className="gd-secondary sh-dialog-action" onClick={() => finish(`${x.name} saved`)}>Save</button>}
        <button type="button" className="gd-secondary sh-dialog-action" onClick={() => finish(`${x.name} started`, {})}>Start now</button>
        <button type="button" className="gd-primary sh-dialog-action" onClick={() => finish(`${x.name} planned`, { in_min: minutes })}>Plan it</button>
      </div>
    </Dialog>
  );
}

// The hub's limits (internal/hub/presets.go).
const MIN = { lo: 5, hi: 25, start: 13 }, MAX = { lo: 18, hi: 31, start: 28 }, GAP = 3;

/** Starts a mode, or changes the one that runs. Its temperatures stay with it. */
function StartVacation({ m, s, close }: { m: VacationMode; s: HubState; close: () => void }) {
  const { run } = useActions();
  const scenes = s.scenes ?? [];
  const running = s.vacation?.active?.mode === m.id;
  const [minutes, setMinutes] = useState(0);
  const [scene, setScene] = useState(scenes[0]?.id ?? "");
  const at = scenes.findIndex((x) => x.id === scene);
  const [min, setMin] = useState(m.min_temp);
  const [max, setMax] = useState(m.max_temp);
  const changed = min !== m.min_temp || max !== m.max_temp;
  const finish = (start: boolean) => {
    close();
    run(async () => {
      if (changed) await api(`/api/vacation/modes/${m.id}`, { ...m, min_temp: min, max_temp: max });
      if (start) await api("/api/vacation/start", { mode: m.id, ...(minutes > 0 && { scene, back_in_min: minutes }) });
    }, start ? `Vacation started: ${m.name}` : `${m.name} saved`);
  };
  const minTop = max === null ? MIN.hi : Math.min(MIN.hi, max - GAP);
  const maxLow = min === null ? MAX.lo : Math.max(MAX.lo, min + GAP);
  return (
    <Dialog title={m.name} close={close} className="sh-away-dialog">
      <div className="sh-temps">
        <Temperature label="Heat below" value={min} lo={MIN.lo} hi={minTop} change={setMin}
          toggle={() => setMin(min === null ? Math.min(MIN.start, minTop) : null)} />
        <Temperature label="Cool above" value={max} lo={maxLow} hi={MAX.hi} change={setMax}
          toggle={() => setMax(max === null ? Math.max(MAX.start, maxLow) : null)} />
      </div>
      {!running && <p>The lights go off{m.arm ? " and the alarm is armed" : ""}.</p>}
      {!running && scenes.length > 0 && (
        <>
          <h3>Get the house ready for our return</h3>
          <Arrival minutes={minutes} change={setMinutes} step={60}
            quick={[["No", 0], ["1 day", DAY], ["3 days", 3 * DAY], ["1 week", 7 * DAY], ["2 weeks", 14 * DAY]]}>
            <div className="sh-setpoint" role="group" aria-label="The button that starts">
              <button type="button" className="gd-icon-button" aria-label="Previous button" disabled={at <= 0} onClick={() => setScene(scenes[at - 1].id)}>
                <ChevronLeft aria-hidden="true" />
              </button>
              <span className="sh-choice" aria-live="polite">{scenes[at]?.name}</span>
              <button type="button" className="gd-icon-button" aria-label="Next button" disabled={at >= scenes.length - 1} onClick={() => setScene(scenes[at + 1].id)}>
                <ChevronRight aria-hidden="true" />
              </button>
            </div>
          </Arrival>
        </>
      )}
      <div className="sh-dialog-foot">
        {(changed || running) && (
          <button type="button" className={`${running ? "gd-primary" : "gd-secondary"} sh-dialog-action`} disabled={!changed} onClick={() => finish(false)}>Save</button>
        )}
        {!running && <button type="button" className="gd-primary sh-dialog-action" onClick={() => finish(true)}>Start vacation</button>}
      </div>
    </Dialog>
  );
}

/** One tap alone could be an accident. */
export function EndVacation() {
  const { run } = useActions();
  const [sure, setSure] = useState(false);
  useEffect(() => {
    if (!sure) return;
    const timer = setTimeout(() => setSure(false), 4000);
    return () => clearTimeout(timer);
  }, [sure]);
  return (
    <button type="button" className="gd-secondary sh-end-vacation"
      onClick={() => (sure ? run(() => api("/api/vacation/end"), "Vacation ended") : setSure(true))}>
      {sure ? "Tap again to end" : "End vacation"}
    </button>
  );
}
