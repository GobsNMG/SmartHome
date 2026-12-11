import type { ReactNode } from "react";
import { Camera, ChevronLeft, ChevronRight } from "lucide-react";

import { fmtTime, levelTone, useAuthImage, type HubEvent, type Tone } from "@/lib/hub";
import type { Pages } from "@/lib/kiosk";
import { useActions } from "./actions";

// Small pieces shared by the views, drawn with the Glassy Dashboard classes.

export function ViewHead({ title, description, actions }: { title: string; description: ReactNode; actions?: ReactNode }) {
  return (
    <header className="gd-view-head">
      <div>
        <h1>{title}</h1>
        <p>{description}</p>
      </div>
      {actions && <div className="gd-view-actions">{actions}</div>}
    </header>
  );
}

/**
 * A sensor value: a label, the figure and where it comes from. The tile stays
 * neutral while all is well; activity (ochre) colours the figure, an alarm
 * (coral) fills the tile.
 */
export function Tile({ title, value, detail, tone, pulse }: {
  title: string;
  value: ReactNode;
  detail: ReactNode;
  tone?: Tone;
  pulse?: boolean;
}) {
  return (
    <article className="gd-metric sh-tile" data-tone={tone} data-pulse={pulse || undefined} data-gd-enter>
      <span className="gd-metric-head">{title}</span>
      <strong className="gd-metric-value">{value}</strong>
      <span className="gd-metric-caption">{detail}</span>
    </article>
  );
}

/** The big state line of a panel (Locked, Armed…), in the panel's tone. */
export function Big({ children, tone }: { children: ReactNode; tone?: Tone }) {
  return <div className="sh-big" data-tone={tone}>{children}</div>;
}

/** A coloured dot and quiet words. With a tick, the dot blinks each time the tick changes. */
export function Status({ tone, tick, children }: { tone: Tone; tick?: number; children: ReactNode }) {
  return (
    <span className="gd-status" data-state={tone}>
      <i aria-hidden="true" key={tick} data-tick={tick === undefined ? undefined : ""} />
      {children}
    </span>
  );
}

/** Renders an image fetched with Authorization: Bearer via a managed Blob URL. */
export function AuthImg({ path, alt, className }: { path: string; alt: string; className?: string }) {
  const { url, failed } = useAuthImage(path);
  if (!url) {
    return (
      <span className={className ? `${className} sh-auth-img-empty` : "sh-auth-img-empty"} role="img" aria-label={alt}>
        {failed ? "Unavailable" : "Loading…"}
      </span>
    );
  }
  return <img className={className} src={url} alt={alt} />;
}

/** Turns the pages of a list on the kiosk (usePages); nothing when one page holds it all. */
export function Pager({ of, label }: { of: Pages<unknown>; label: string }) {
  if (of.count < 2) return null;
  return (
    <div className="sh-pager" role="group" aria-label={label}>
      <button type="button" className="gd-icon-button" aria-label="Previous page" disabled={of.page === 0} onClick={() => of.turn(-1)}>
        <ChevronLeft aria-hidden="true" />
      </button>
      <span aria-live="polite">{of.page + 1}/{of.count}</span>
      <button type="button" className="gd-icon-button" aria-label="Next page" disabled={of.page === of.count - 1} onClick={() => of.turn(1)}>
        <ChevronRight aria-hidden="true" />
      </button>
    </div>
  );
}

export function EventTable({ events, empty }: { events: HubEvent[]; empty: string }) {
  const { showSnapshot } = useActions();
  return (
    <div className="gd-table-scroll sh-events">
      <table>
        <thead>
          <tr><th scope="col">Time</th><th scope="col">Kind</th><th scope="col">Event</th></tr>
        </thead>
        <tbody>
          {events.map((e) => (
            <tr key={e.id} data-level={e.level}>
              <td>{fmtTime(e.time)}</td>
              <td><Status tone={levelTone(e.level)}>{e.kind}</Status></td>
              <td className="sh-msg"><div>
                {e.msg}
                {e.snapshot && (
                  <button type="button" className="sh-snap-button" aria-label="Show the camera snapshot"
                    onClick={() => showSnapshot(e.snapshot!, `${fmtTime(e.time)} · ${e.msg}`)}>
                    <Camera aria-hidden="true" />
                  </button>
                )}
              </div></td>
            </tr>
          ))}
        </tbody>
      </table>
      {events.length === 0 && <p className="gd-empty">{empty}</p>}
    </div>
  );
}
