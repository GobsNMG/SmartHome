import { useState } from "react";

import { Panel } from "@/components/ui/glassy-dashboard";
import type { HubEvent } from "@/lib/hub";
import { useKiosk, usePages } from "@/lib/kiosk";
import { EventTable, Pager, ViewHead } from "./parts";

const FILTERS = [
  { id: "", label: "All" },
  { id: "door", label: "Door" },
  { id: "access", label: "Access" },
  { id: "security", label: "Security" },
  { id: "alert", label: "Alerts" },
];

export function LogView({ events }: { events: HubEvent[] }) {
  const [filter, setFilter] = useState("");
  const shown = events
    .filter((e) => !filter || (filter === "alert" ? e.level === "alert" : e.kind === filter))
    .slice(0, 150);
  const kiosk = useKiosk();
  // A page of the kiosk is 278 px of rows: 36 for a line, 53 for a long event on two.
  const pages = usePages(shown, 278, (e) => (e.msg.length > 74 ? 53 : 36));
  const table = <EventTable events={pages.shown} empty="No events match this filter" />;
  return (
    <>
      <ViewHead title="Activity log" description="Everything the hub saw, newest first"
        actions={<>
          <Pager of={pages} label="Pages of the log" />
          <div className="gd-period" role="group" aria-label="Filter the log">
            {FILTERS.map((f) => (
              <button type="button" key={f.id} aria-pressed={filter === f.id} onClick={() => { setFilter(f.id); pages.turn(-pages.page); }}>{f.label}</button>
            ))}
          </div>
        </>} />
      {kiosk ? <section className="gd-panel sh-log" data-gd-enter>{table}</section> : <Panel title={filter === "alert" ? "Alerts" : FILTERS.find((f) => f.id === filter)!.label + " events"}
        subtitle={`${shown.length} shown`} className="sh-log">
        {table}
      </Panel>}
    </>
  );
}
