import { useEffect } from "react";

// A siren the page plays itself (Web Audio): no sound file to load. Browsers
// start sound only after a touch, a click or a key on the page, so the first
// one unlocks it; the kiosk's Chromium starts it at once
// (--autoplay-policy=no-user-gesture-required in scripts/kiosk.sh).

let audio: AudioContext | null = null;

function context(): AudioContext | null {
  try {
    audio ??= new AudioContext();
    if (audio.state === "suspended") void audio.resume();
    return audio;
  } catch {
    return null;
  }
}

function tone(ctx: AudioContext, freq: number, at: number, length: number) {
  const osc = ctx.createOscillator();
  const gain = ctx.createGain();
  osc.type = "square";
  osc.frequency.value = freq;
  gain.gain.setValueAtTime(0.0001, at);
  gain.gain.exponentialRampToValueAtTime(0.12, at + 0.02);
  gain.gain.exponentialRampToValueAtTime(0.0001, at + length);
  osc.connect(gain).connect(ctx.destination);
  osc.start(at);
  osc.stop(at + length + 0.05);
}

/** Sounds two alternating tones every 1.2 s while `on`. */
export function useSiren(on: boolean) {
  useEffect(() => {
    const unlock = () => { context(); };
    addEventListener("pointerdown", unlock, { once: true });
    addEventListener("keydown", unlock, { once: true });
    if (!on) {
      return () => {
        removeEventListener("pointerdown", unlock);
        removeEventListener("keydown", unlock);
      };
    }
    const beep = () => {
      const ctx = context();
      if (!ctx || ctx.state !== "running") return;
      const t = ctx.currentTime;
      tone(ctx, 880, t, 0.28);
      tone(ctx, 660, t + 0.32, 0.28);
    };
    beep();
    const timer = window.setInterval(beep, 1200);
    return () => {
      window.clearInterval(timer);
      removeEventListener("pointerdown", unlock);
      removeEventListener("keydown", unlock);
    };
  }, [on]);
}
