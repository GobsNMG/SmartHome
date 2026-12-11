import { useEffect, useRef, useState } from "react";
import { Building2, Delete, Flame, Link2, Siren, Unlink, Wind } from "lucide-react";

import { Dialog, Panel } from "@/components/ui/glassy-dashboard";
import { ON_PI, api, floorName, fmtTime, type BuildingLink } from "@/lib/hub";
import { useKiosk } from "@/lib/kiosk";
import { useSiren } from "@/lib/siren";
import { useActions } from "./actions";
import { Big } from "./parts";

// This home's side of the building's alarms (internal/api/buildinglink.go):
// the link, made on the Pi's screen with a code from the building's screen,
// and the building's warning, full screen.

/** The Building panel of the Security view. */
export function BuildingPanel({ link }: { link: BuildingLink | undefined }) {
  const { run, askPIN } = useActions();
  const [linking, setLinking] = useState(false);
  const kiosk = useKiosk();
  if (!link) return null;

  const unlink = async () => {
    const pin = await askPIN("PIN to unlink the building");
    if (pin) run(() => api("/api/building/unlink", { pin }), "This home no longer reports to its building");
  };
  const tone = !link.linked ? undefined : link.removed ? "coral" : link.online ? "teal" : "ochre";
  const status = !link.linked ? "Not linked"
    : link.removed ? "Removed by the building"
    : link.online ? `${link.name} · ${link.building}` : "Building not answering";
  const detail = !link.linked
    ? "A fire or a gas leak here warns the neighbours, and theirs warn you." + (kiosk ? "" : " The building learns the alarm and the floor, nothing else.")
    : link.removed || !link.online ? (link.error ?? "Trying again")
    : kiosk ? `${floorName(link.floor)} · reports fire and gas`
    : `${floorName(link.floor)} · reports fire and gas every 30 s · ${link.url?.replace(/^https?:\/\//, "")}`;

  return (
    <Panel title="Building" subtitle="Alarms shared with the neighbours" className="sh-span sh-building" tone={link.removed ? "coral" : undefined}>
      <Big tone={tone}>{status}</Big>
      <p className="sh-sub">{detail}</p>
      {ON_PI ? (
        <div className="sh-actions sh-wrap">
          <button type="button" className={link.linked ? "gd-secondary" : "gd-primary"} onClick={() => setLinking(true)}>
            <Link2 aria-hidden="true" />{link.linked ? "Link again" : "Connect to building"}
          </button>
          {link.linked && (
            <button type="button" className="gd-secondary" onClick={unlink}><Unlink aria-hidden="true" />Unlink</button>
          )}
        </div>
      ) : (
        <p className="sh-sub">The link is made on the Pi's own screen.</p>
      )}
      {linking && <LinkDialog close={() => setLinking(false)} />}
    </Panel>
  );
}

const KEY_ROWS = ["1234567890", "QWERTYUIOP", "ASDFGHJKL:", "ZXCVBNM.-"].map((r) => r.split(""));

/**
 * The building's address and code, typed on the Pi's touchscreen (or a real
 * keyboard), then the PIN.
 */
function LinkDialog({ close }: { close: () => void }) {
  const { askPIN, run } = useActions();
  const [url, setUrl] = useState("");
  const [code, setCode] = useState("");
  const [field, setField] = useState<"url" | "code">("url");
  const [busy, setBusy] = useState(false);
  const set = field === "url" ? setUrl : setCode;
  const type = (k: string) => set((v) => (v.length >= 40 ? v : v + k));
  const back = () => set((v) => v.slice(0, -1));

  // While the PIN pad is open, the keys are the PIN's.
  const asking = useRef(false);
  const latest = useRef({ type, back });
  useEffect(() => { latest.current = { type, back }; });
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.ctrlKey || e.altKey || e.metaKey || asking.current) return;
      if (/^[a-zA-Z0-9.:-]$/.test(e.key)) latest.current.type(e.key.toUpperCase());
      else if (e.key === "Backspace") latest.current.back();
      else if (e.key === "Tab") setField((f) => (f === "url" ? "code" : "url"));
      else return;
      e.preventDefault();
    };
    addEventListener("keydown", onKey);
    return () => removeEventListener("keydown", onKey);
  }, []);

  const connect = async () => {
    asking.current = true;
    const pin = await askPIN("PIN to link the building").finally(() => { asking.current = false; });
    if (!pin) return;
    setBusy(true);
    run(async () => {
      try {
        const r = await api<{ building: string; name: string; floor: number }>("/api/building/link", { url: url.toLowerCase(), code, pin });
        close();
        return r;
      } finally {
        setBusy(false);
      }
    }, "Linked to the building");
  };

  return (
    <Dialog title="Connect to building" className="sh-kbd-dialog sh-link-dialog" close={close}>
      <div className="sh-kbd">
        <div className="sh-link-fields">
          <button type="button" className="sh-kbd-input" data-active={field === "url"} onClick={() => setField("url")}>
            <small>Address</small>{url.toLowerCase() || "192.168.0.50:8091"}
          </button>
          <button type="button" className="sh-kbd-input" data-active={field === "code"} onClick={() => setField("code")}>
            <small>Code</small>{code || "XXXX-XXXX-XXXX-XXXX"}
          </button>
        </div>
        <div className="sh-keyboard">
          {KEY_ROWS.flat().map((k) => <button type="button" key={k} onClick={() => type(k)}>{k}</button>)}
          <button type="button" aria-label="Delete" onClick={back}><Delete aria-hidden="true" /></button>
          <button type="button" className="sh-w2" onClick={close}>Cancel</button>
          <button type="button" className="sh-w5" onClick={() => setField(field === "url" ? "code" : "url")}>
            {field === "url" ? "Next: code" : "Back: address"}
          </button>
          <button type="button" className="sh-w3 sh-ok" disabled={busy || !url || code.replace(/[^A-Z0-9]/g, "").length < 16} onClick={connect}>
            Connect
          </button>
        </div>
      </div>
    </Dialog>
  );
}

/**
 * The building's warning, full screen with a siren: fire or gas on another
 * floor, or a test. "I understand" hides it until the alarms change.
 */
export function BuildingWarning({ link }: { link: BuildingLink | undefined }) {
  const ref = useRef<HTMLDialogElement>(null);
  const alarms = link?.alarms ?? [];
  const active = alarms.length > 0 || !!link?.test;
  const key = JSON.stringify([alarms.map((a) => `${a.kind}/${a.floor}`), !!link?.test]);
  const [heard, setHeard] = useState("");
  const show = active && heard !== key;
  useSiren(show && alarms.length > 0);

  useEffect(() => {
    const d = ref.current;
    if (!d) return;
    if (show && !d.open) d.showModal();
    else if (!show && d.open) d.close();
  }, [show]);

  const fire = alarms.some((a) => a.kind === "fire");
  const title = alarms.length === 0 ? "Test alarm" : fire ? "Fire in the building" : "Gas in the building";
  const Icon = alarms.length === 0 ? Siren : fire ? Flame : Wind;

  return (
    <dialog ref={ref} className="gd-dialog sh-alarm sh-bld-warning" data-kind={alarms.length === 0 ? "test" : fire ? "heat" : "gas"}
      aria-labelledby="sh-bld-warning-title" onCancel={(e) => e.preventDefault()}>
      {show && (
        <section className="gd-dialog-inner">
          <span className="sh-alarm-icon" aria-hidden="true"><Icon /></span>
          <h2 id="sh-bld-warning-title">{title}</h2>
          {alarms.map((a) => (
            <p className="sh-alarm-msg" key={`${a.kind}/${a.floor}`}>
              <strong>{a.kind === "fire" ? "Fire" : "Gas"} · {floorName(a.floor)}</strong> · since {fmtTime(a.since)}
            </p>
          ))}
          <p className="sh-alarm-msg">
            {alarms.length === 0
              ? `${link?.building ?? "The building"} is testing its alarm: nothing to do.`
              : fire
                ? "Leave by the stairs, do not take the lift. Close the doors behind you."
                : "No flames, no switches. Leave by the stairs, do not take the lift."}
          </p>
          <p className="sh-sub"><Building2 aria-hidden="true" className="sh-inline-icon" /> From {link?.building ?? "the building"} · the floor only, never the apartment</p>
          <button type="button" className="gd-primary sh-ack" onClick={() => setHeard(key)}>I understand</button>
        </section>
      )}
    </dialog>
  );
}
