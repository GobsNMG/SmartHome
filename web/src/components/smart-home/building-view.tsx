import { useState, type FormEvent } from "react";
import { BellOff, Flame, Plus, Siren, Trash2, Wind } from "lucide-react";

import { Dialog, Panel } from "@/components/ui/glassy-dashboard";
import {
  api, floorName, fmtTime, useNow, type Apartment, type BuildingState, type HubEvent, type Tone,
} from "@/lib/hub";
import { useSiren } from "@/lib/siren";
import { useActions } from "./actions";
import { EventTable, Status, ViewHead } from "./parts";

// The building's screen (a building's alarm hub, internal/api/building.go):
// every apartment by floor, the alarms, and the codes that link apartments.
// It shows what the building knows and no more: no camera, door or name of
// who lives there.

type Alarm = { apt: Apartment; kind: "fire" | "gas"; since: string };

const ago = (iso: string, now: number) => {
  const s = Math.max(0, Math.round((now - Date.parse(iso)) / 1000));
  return s < 90 ? `${s} s` : s < 5400 ? `${Math.round(s / 60)} min` : `${Math.round(s / 3600)} h`;
};

export function BuildingView({ s, events }: { s: BuildingState; events: HubEvent[] }) {
  const { run } = useActions();
  const [adding, setAdding] = useState(false);
  const now = useNow(5000).getTime();
  useSiren(s.unacked);

  const alarms: Alarm[] = s.apartments.flatMap((apt) => [
    ...(apt.fire ? [{ apt, kind: "fire" as const, since: apt.fire }] : []),
    ...(apt.gas ? [{ apt, kind: "gas" as const, since: apt.gas }] : []),
  ]).sort((a, b) => a.since.localeCompare(b.since));
  const floors = [...new Set(s.apartments.map((a) => a.floor))].sort((a, b) => b - a);
  const online = s.apartments.filter((a) => a.online).length;

  return (
    <>
      <ViewHead
        title={s.name}
        description={`Building alarm hub · ${s.apartments.length} apartments · ${online} answering`}
        actions={(
          <>
            <button type="button" className="gd-secondary" onClick={() => run(
              () => api("/api/building/test", { on: !s.test }),
              s.test ? "Test alarm stopped" : "Test alarm sent to every apartment",
            )}>
              <Siren aria-hidden="true" />{s.test ? "Stop the test" : "Test alarm"}
            </button>
            <button type="button" className="gd-primary" onClick={() => setAdding(true)}>
              <Plus aria-hidden="true" />Add apartment
            </button>
          </>
        )}
      />

      {alarms.length > 0 && (
        <Panel title={alarms.length === 1 ? "Alarm" : `${alarms.length} alarms`} subtitle="Every other apartment is warned, with the floor only" tone="coral"
          action={s.unacked ? (
            <button type="button" className="gd-primary sh-danger" onClick={() => run(() => api("/api/building/ack"), "Alarm acknowledged")}>
              <BellOff aria-hidden="true" />Acknowledge
            </button>
          ) : <span className="sh-sub">Acknowledged</span>}>
          <ul className="sh-bld-alarms">
            {alarms.map((a) => (
              <li key={a.apt.id + a.kind} data-kind={a.kind}>
                {a.kind === "fire" ? <Flame aria-hidden="true" /> : <Wind aria-hidden="true" />}
                <strong>{a.kind === "fire" ? "Fire" : "Gas"} · {a.apt.name}</strong>
                <span>{floorName(a.apt.floor)} · since {fmtTime(a.since)}{a.apt.online ? "" : ` · not answering for ${ago(a.apt.last_seen ?? a.since, now)}`}</span>
              </li>
            ))}
          </ul>
        </Panel>
      )}

      {s.test && (
        <Panel title="Test alarm" subtitle={`Since ${fmtTime(s.test)} · every apartment's screen shows it`} tone="ochre">
          <p className="sh-sub">It stops by itself after two minutes.</p>
        </Panel>
      )}

      {s.apartments.length === 0 ? (
        <Panel title="No apartment yet" subtitle="Add apartment shows a code: type it on the apartment's own screen, under Security → Building">
          <p className="sh-sub">Each apartment links with its own key. The building learns its name and floor from you, nothing else.</p>
        </Panel>
      ) : (
        <div className="sh-floors">
          {floors.map((floor) => (
            <section className="sh-floor" key={floor} data-gd-enter>
              <h2>{floorName(floor)}</h2>
              <div className="sh-apts">
                {s.apartments.filter((a) => a.floor === floor).map((a) => <AptCard key={a.id} a={a} now={now} />)}
              </div>
            </section>
          ))}
        </div>
      )}

      <Panel title="Activity" subtitle="What the building heard, newest first" className="sh-span">
        <EventTable events={events.slice(0, 60)} empty="Nothing yet" />
      </Panel>

      {adding && <AddApartment s={s} close={() => setAdding(false)} />}
    </>
  );
}

function AptCard({ a, now }: { a: Apartment; now: number }) {
  const { run, askPIN } = useActions();
  const state = a.fire ? "fire" : a.gas ? "gas" : a.online ? "ok" : "offline";
  const tone: Tone = state === "ok" ? "teal" : state === "offline" ? "ink" : "coral";
  const text = a.fire ? `Fire since ${fmtTime(a.fire)}`
    : a.gas ? `Gas since ${fmtTime(a.gas)}`
    : a.online ? "Answering"
    : a.last_seen ? `Not answering for ${ago(a.last_seen, now)}` : "Not connected yet";
  const remove = async () => {
    const pin = await askPIN(`PIN to remove ${a.name}`);
    if (pin) run(() => api(`/api/building/apartments/${encodeURIComponent(a.id)}/remove`, { pin }), `${a.name} removed`);
  };
  return (
    <article className="sh-apt" data-state={state}>
      <header>
        <strong>{a.name}</strong>
        {a.sim && <small>Simulated</small>}
      </header>
      <Status tone={tone}>{text}</Status>
      <button type="button" className="gd-icon-button sh-apt-remove" aria-label={`Remove ${a.name}`} title={`Remove ${a.name}`} onClick={remove}>
        <Trash2 aria-hidden="true" />
      </button>
    </article>
  );
}

type Shown = { code: string; name: string; floor: number; url: string; expires_at: string };

/** Names an apartment, then shows the code its screen links with (PIN first). */
function AddApartment({ s, close }: { s: BuildingState; close: () => void }) {
  const { askPIN, toast } = useActions();
  const [name, setName] = useState(`Ap. ${s.apartments.length + 1}`);
  const [floor, setFloor] = useState("0");
  const [shown, setShown] = useState<Shown | null>(null);
  const [busy, setBusy] = useState(false);
  const now = useNow(1000).getTime();

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const pin = await askPIN(`PIN to add ${name.trim()}`);
    if (!pin) return;
    setBusy(true);
    try {
      setShown(await api<Shown>("/api/building/apartments/code", { name: name.trim(), floor: Number(floor), pin }));
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const left = shown ? Math.max(0, Math.round((Date.parse(shown.expires_at) - now) / 1000)) : 0;
  return (
    <Dialog title={shown ? `Link ${shown.name}` : "Add apartment"} className="sh-bld-dialog" close={close}>
      {shown ? (
        <div className="sh-bld-code">
          <p className="sh-sub">On the apartment's screen: Security → Building → Connect. Type the address and the code.</p>
          <dl>
            <dt>Address</dt><dd><code>{shown.url.replace(/^http:\/\//, "") || "—"}</code></dd>
            <dt>Code</dt><dd><code className="sh-bld-code-big">{shown.code}</code></dd>
          </dl>
          <p className="sh-sub">
            {left > 0 ? `${shown.name} · ${floorName(shown.floor)} · good once, for ${Math.floor(left / 60)}:${String(left % 60).padStart(2, "0")}` : "The code expired: make a new one"}
          </p>
          <div className="sh-actions">
            <button type="button" className="gd-secondary" onClick={() => { setShown(null); setName(`Ap. ${s.apartments.length + 2}`); }}>Another apartment</button>
            <button type="button" className="gd-primary" onClick={close}>Done</button>
          </div>
        </div>
      ) : (
        <form className="sh-connect-form" onSubmit={submit} autoComplete="off">
          <label className="sh-connect-label" htmlFor="sh-apt-name">Apartment, as the building names it</label>
          <div className="sh-connect-field">
            <input id="sh-apt-name" value={name} maxLength={40} onChange={(e) => setName(e.target.value)} />
          </div>
          <label className="sh-connect-label" htmlFor="sh-apt-floor">Floor (0 for the ground floor)</label>
          <div className="sh-connect-field">
            <input id="sh-apt-floor" type="number" inputMode="numeric" min={0} max={200} value={floor} onChange={(e) => setFloor(e.target.value)} />
          </div>
          <button type="submit" className="gd-primary" disabled={busy || !name.trim() || floor === ""}>Show the code</button>
        </form>
      )}
    </Dialog>
  );
}
