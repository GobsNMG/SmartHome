import { useCallback, useEffect, useRef, useState } from "react";
import { Lock, LockOpen } from "lucide-react";

import { ON_PI, doorView, type HubState } from "@/lib/hub";

// The Pi's own screen hangs by the door, where anybody inside can reach it. Its
// touch is locked while the door is: the dashboard stays in view and live, but
// only the padlock answers, and it asks for the admin PIN. The page sets inert
// on everything else. Phones and laptops never lock here.

/** Untouched this long with the door locked, the touch locks itself. */
const IDLE_MS = 2 * 60_000;

/**
 * Whether the touch is locked. It starts locked (a reload never opens it), and
 * locks again when the door locks after an opening, when lockdown starts, when
 * nobody has touched it for IDLE_MS, and when the padlock asks for it. A hub
 * without a PIN cannot check one, so there it never locks.
 */
export function useTouchLock(s: HubState | null) {
  const [on, setOn] = useState(ON_PI);
  const lock = useCallback(() => {
    if (!ON_PI) return;
    // An open dialog would cover the padlock and still take touches. Each one
    // answers "cancelled" when closed; only an alarm stays.
    document.querySelectorAll<HTMLDialogElement>("dialog[open]:not(.sh-alarm)").forEach((d) => d.close());
    setOn(true);
  }, []);
  const unlock = useCallback(() => setOn(false), []);

  const door = s ? doorView(s) : null;
  const closed = !door?.open;
  const lockdown = !!door?.lockdown;
  const was = useRef({ closed, lockdown });
  useEffect(() => {
    const before = was.current;
    was.current = { closed, lockdown };
    if ((closed && !before.closed) || (lockdown && !before.lockdown)) lock();
  }, [closed, lockdown, lock]);

  useEffect(() => {
    if (!ON_PI || on || !closed) return;
    let timer = window.setTimeout(lock, IDLE_MS);
    const touched = () => {
      clearTimeout(timer);
      timer = window.setTimeout(lock, IDLE_MS);
    };
    const kinds = ["pointerdown", "pointermove", "wheel", "keydown"] as const;
    kinds.forEach((k) => addEventListener(k, touched, { capture: true, passive: true }));
    return () => {
      clearTimeout(timer);
      kinds.forEach((k) => removeEventListener(k, touched, { capture: true }));
    };
  }, [on, closed, lock]);

  const available = ON_PI && s?.security.pin_set !== false;
  return { available, locked: available && on, lock, unlock };
}

/** The padlock, last in the top bar: it asks for the PIN, or locks the touch. */
export function LockButton({ locked, onPress }: { locked: boolean; onPress: () => void }) {
  return (
    <button type="button" className="gd-icon-button sh-lock-button"
      title={locked ? "Unlock the touchscreen" : "Lock the touchscreen"} aria-label={locked ? "Unlock the touchscreen" : "Lock the touchscreen"} onClick={onPress}>
      {locked ? <Lock aria-hidden="true" /> : <LockOpen aria-hidden="true" />}
    </button>
  );
}
