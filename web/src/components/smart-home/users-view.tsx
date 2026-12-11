import { useEffect, useRef, useState } from "react";
import { Ban, Check, Smartphone, Trash2, UserPlus, X } from "lucide-react";

import { Dialog, Panel } from "@/components/ui/glassy-dashboard";
import { ON_PI, api, useNow, type HubState, type Phone, type User } from "@/lib/hub";
import { useKiosk, usePages } from "@/lib/kiosk";
import { useActions } from "./actions";
import { Pager, ViewHead } from "./parts";

/** "11 Dec, 08:16": what fits beside the buttons on the kiosk. */
const short = (t: string) => new Date(t).toLocaleString("en-GB", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });

export function UsersView({ s }: { s: HubState }) {
  const { run, askPIN, askText } = useActions();
  const room = s.enroll ? 3 : 4;
  const users = usePages(s.users, room);

  const add = async () => {
    const name = await askText("Name of the new user");
    if (!name) return;
    const pin = await askPIN("Admin PIN");
    if (pin) run(() => api("/api/users/enroll", { name, pin }));
  };

  return (
    <>
      <ViewHead title="Users" description="Residents, each with their own RFID tag"
        actions={<button type="button" className="gd-primary" onClick={add}><UserPlus aria-hidden="true" />Add user</button>} />
      <div className="sh-users">
        {s.enroll && <Enroll name={s.enroll.name} until={s.enroll.until} />}
        <Panel title="Residents" subtitle={`${s.users.length} ${s.users.length === 1 ? "tag" : "tags"} enrolled`}
          action={<Pager of={users} label="Pages of residents" />}>
          <ul className="sh-user-list">
            {users.shown.map((u) => <UserRow key={u.id} u={u} />)}
          </ul>
          {s.users.length === 0 && <p className="gd-empty">No users yet. Tap Add user, then scan their tag.</p>}
        </Panel>
        <Phones s={s} room={room} />
      </div>
    </>
  );
}

function Enroll({ name, until }: { name: string; until: string }) {
  const { run } = useActions();
  const now = useNow(1000);
  const left = Math.max(0, Math.round((Date.parse(until) - now.getTime()) / 1000));
  return (
    <section className="gd-panel sh-enroll" data-gd-enter role="status">
      <div>
        <strong>Tap the new tag for {name} on the reader</strong>
        <small>{left}s left</small>
      </div>
      <button type="button" className="gd-secondary" onClick={() => run(() => api("/api/users/enroll/cancel"))}>
        <X aria-hidden="true" />Cancel
      </button>
    </section>
  );
}

function UserRow({ u }: { u: User }) {
  const kiosk = useKiosk();
  const { run, askPIN } = useActions();
  const toggle = async () => {
    const pin = await askPIN("Admin PIN");
    if (pin) run(() => api(`/api/users/${u.id}/enable`, { on: !u.enabled, pin }));
  };
  const remove = async () => {
    const pin = await askPIN(`PIN to delete ${u.name}`);
    if (pin) run(() => api(`/api/users/${u.id}/delete`, { pin }), "User removed");
  };
  return (
    <li className="sh-user" data-enabled={u.enabled}>
      <span className="sh-avatar" aria-hidden="true">{u.name.slice(0, 1).toUpperCase()}</span>
      <div className="sh-who">
        <strong>{u.name}{!u.enabled && <span className="sh-off"> · disabled</span>}</strong>
        <small>{kiosk ? (u.last_seen ? `Last seen ${short(u.last_seen)}` : "Never used")
          : <>Tag {u.tag} · {u.last_seen ? "last seen " + new Date(u.last_seen).toLocaleString() : "never used"}</>}</small>
      </div>
      <button type="button" className="gd-secondary" aria-label={`${u.enabled ? "Disable" : "Enable"} ${u.name}`} onClick={toggle}>
        {kiosk ? (u.enabled ? <Ban aria-hidden="true" /> : <Check aria-hidden="true" />) : u.enabled ? "Disable" : "Enable"}
      </button>
      <button type="button" className="gd-secondary sh-danger-outline" aria-label={`Delete ${u.name}`} onClick={remove}>
        {kiosk ? <Trash2 aria-hidden="true" /> : "Delete"}
      </button>
    </li>
  );
}

// ------------------------------------------------------------------ phones

type Pairing = { home: string; hubs: string[]; expires_at: string; qr: { size: number; path: string } };

/**
 * Phones pair through a QR code shown here on the Pi's screen (admin PIN):
 * each gets its own token, and Remove ends that one phone's access.
 */
function Phones({ s, room }: { s: HubState; room: number }) {
  const { run, askPIN, toast } = useActions();
  const phones = s.phones ?? [];
  const pages = usePages(phones, room);
  const kiosk = useKiosk();
  const [pairing, setPairing] = useState<Pairing | null>(null);
  const before = useRef<Set<string>>(new Set());

  const add = async () => {
    const pin = await askPIN("Admin PIN to pair a phone");
    if (!pin) return;
    await run(async () => {
      const shown = await api<Pairing>("/api/phones/pairing", { pin });
      before.current = new Set(phones.map((p) => p.id));
      setPairing(shown);
    });
  };

  // The QR code closes by itself once the phone has paired.
  useEffect(() => {
    const paired = pairing && phones.find((p) => !before.current.has(p.id));
    if (paired) {
      setPairing(null);
      toast(`${paired.name} paired`);
    }
  }, [phones, pairing, toast]);

  return (
    <Panel title="Phones" subtitle={`${phones.length} paired${kiosk ? "" : ` with ${s.home ?? "this home"}`}`}
      action={
        <div className="sh-head-actions">
          <Pager of={pages} label="Pages of phones" />
          {ON_PI && <button type="button" className="gd-secondary" onClick={add}><Smartphone aria-hidden="true" />Add phone</button>}
        </div>
      }>
      <ul className="sh-user-list">
        {pages.shown.map((p) => <PhoneRow key={p.id} p={p} />)}
      </ul>
      {phones.length === 0 && (
        <p className="gd-empty">{ON_PI ? "No phones yet. Tap Add phone, then scan the code in the app." : "No phones yet. Pair them from the Pi's screen."}</p>
      )}
      {pairing && <PairingCode p={pairing} close={() => setPairing(null)} />}
    </Panel>
  );
}

function PairingCode({ p, close }: { p: Pairing; close: () => void }) {
  const now = useNow(1000);
  const left = Math.max(0, Math.round((Date.parse(p.expires_at) - now.getTime()) / 1000));
  const side = p.qr.size + 8; // four light modules around the code, as scanners need
  return (
    <Dialog title={`Pair a phone with ${p.home}`} className="sh-qr-dialog" close={close}>
      <div className="sh-qr">
        {left > 0 ? (
          <svg viewBox={`0 0 ${side} ${side}`} role="img" aria-label="QR code to pair a phone" shapeRendering="crispEdges">
            <rect width={side} height={side} fill="#fff" />
            <path d={p.qr.path} transform="translate(4 4)" fill="#000" />
          </svg>
        ) : (
          <p className="sh-qr-gone">This code expired. Close it and tap Add phone again.</p>
        )}
        <p>Scan it in the Smart Home app{left > 0 && ` · ${Math.floor(left / 60)}:${String(left % 60).padStart(2, "0")} left`}</p>
        <small>{p.hubs.join(" · ")}</small>
      </div>
    </Dialog>
  );
}

function PhoneRow({ p }: { p: Phone }) {
  const kiosk = useKiosk();
  const { run, askPIN } = useActions();
  const remove = async () => {
    const pin = await askPIN(`PIN to remove ${p.name}`);
    if (pin) run(() => api(`/api/phones/${encodeURIComponent(p.id)}/remove`, { pin }), "Phone removed");
  };
  return (
    <li className="sh-user">
      <span className="sh-avatar" aria-hidden="true"><Smartphone /></span>
      <div className="sh-who">
        <strong>{p.name}</strong>
        <small>{kiosk ? `${p.encrypted ? "Encrypted" : "Not encrypted"} · ${short(p.last_seen)}`
          : `Paired ${new Date(p.paired).toLocaleDateString()} · last seen ${new Date(p.last_seen).toLocaleString()} · ${p.encrypted ? "Encrypted" : "Not encrypted"}`}</small>
      </div>
      <button type="button" className="gd-secondary sh-danger-outline" aria-label={`Remove ${p.name}`} onClick={remove}>
        {kiosk ? <Trash2 aria-hidden="true" /> : "Remove"}
      </button>
    </li>
  );
}
