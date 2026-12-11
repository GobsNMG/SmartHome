import { useState } from "react";
import { ArrowDown, ArrowUp } from "lucide-react";
import { CartesianGrid, Line, LineChart, ReferenceLine, XAxis, YAxis } from "recharts";

import { Badge } from "@/components/ui/badge-2";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import { ChartContainer, ChartTooltip, type ChartConfig } from "@/components/ui/line-charts-6";
import { useKiosk } from "@/lib/kiosk";
import { useEnergy, type EnergyRange, type EnergyReport, type HubState } from "@/lib/hub";
import { ViewHead } from "./parts";

type Unit = "kwh" | "ron";
type Metric = "produced" | "used" | "balance" | "price";

const RANGES: { id: EnergyRange; label: string; before: string }[] = [
  { id: "today", label: "Today", before: "yesterday by now" },
  { id: "7d", label: "7 days", before: "the 7 days before" },
  { id: "30d", label: "30 days", before: "the 30 days before" },
];
const UNITS: { id: Unit; label: string }[] = [{ id: "kwh", label: "kWh" }, { id: "ron", label: "RON" }];

const CHART = {
  produced: { label: "Solar", color: "var(--en-solar)" },
  used: { label: "House", color: "var(--en-house)" },
  price: { label: "Price", color: "var(--gd-graph-ink)" },
} satisfies ChartConfig;
type Series = keyof typeof CHART;

/** 0.62, 12.4, 283: three figures are enough to compare; money keeps its bani. */
function amount(v: number, unit: Unit) {
  const digits = unit === "ron" || Math.abs(v) < 10 ? 2 : Math.abs(v) < 100 ? 1 : 0;
  return v.toFixed(digits).replace("-", "−");
}
const signed = (v: number, unit: Unit) => (v > 0 ? "+" : "") + amount(v, unit);
const unitName = (unit: Unit) => (unit === "ron" ? "RON" : "kWh");
const watts = (w: number) => (w < 1000 ? `${Math.round(w)} W` : `${(w / 1000).toFixed(1)} kW`);

const hour = (d: Date) => `${String(d.getHours()).padStart(2, "0")}:00`;
const day = (d: Date) => d.toLocaleDateString("en-GB", { day: "numeric", month: "short" });
const weekday = (d: Date) => d.toLocaleDateString("en-GB", { weekday: "short", day: "numeric" });

/** The change from before, in percent; null when before is too small to compare with. */
const change = (now: number, before: number) => (before < 0.1 ? null : ((now - before) / before) * 100);

interface Row {
  t: string;
  partial: boolean;
  produced?: number;
  used?: number;
  price: number;
}

const rows = (r: EnergyReport, unit: Unit): Row[] =>
  r.points.map((p) => ({ t: p.t, partial: !!p.partial, produced: p.produced?.[unit], used: p.used?.[unit], price: p.price }));

export default function EnergyView({ s }: { s: HubState }) {
  const [range, setRange] = useState<EnergyRange>("today");
  const [unit, setUnit] = useState<Unit>("kwh");
  const [metric, setMetric] = useState<Metric>("balance");
  const { report, error } = useEnergy(range, s.power_w);
  // The table repeats the chart, whose values show under a finger.
  const kiosk = useKiosk();

  return (
    <>
      <ViewHead title="Energy"
        description={report
          ? `Now: panels ${watts(report.now.solar_w)}, house ${watts(report.now.house_w)}`
          : error ?? "Loading…"}
        actions={
          <>
            <Choice label="Period" options={RANGES} value={range} choose={setRange} />
            <Choice label="Unit" options={UNITS} value={unit} choose={setUnit} />
          </>
        } />
      {report && (
        <div className="sh-energy" data-loading={report.range !== range || undefined}>
          <Card className="gd-panel sh-energy-card">
            <CardHeader className="sh-energy-tiles">
              <Tiles r={report} unit={unit} metric={metric} choose={setMetric} />
            </CardHeader>
            <CardContent className="sh-energy-plot">
              <EnergyChart r={report} unit={unit} metric={metric} />
            </CardContent>
          </Card>
          <Sources r={report} />
          {!kiosk && <EnergyTable r={report} unit={unit} />}
        </div>
      )}
    </>
  );
}

function Choice<T extends string>({ label, options, value, choose }: {
  label: string;
  options: { id: T; label: string }[];
  value: T;
  choose: (id: T) => void;
}) {
  return (
    <div className="gd-period" role="group" aria-label={label}>
      {options.map((o) => (
        <button type="button" key={o.id} aria-pressed={value === o.id} onClick={() => choose(o.id)}>{o.label}</button>
      ))}
    </div>
  );
}

/** The totals; pressing one shows it in the chart. */
function Tiles({ r, unit, metric, choose }: { r: EnergyReport; unit: Unit; metric: Metric; choose: (m: Metric) => void }) {
  const { total, previous } = r;
  const { before } = RANGES.find((x) => x.id === r.range)!;
  const name = unitName(unit);
  const balance = total.balance[unit];
  const tiles: { id: Metric; label: string; value: string; unit: string; change: number | null; moreIsGood: boolean; detail: string }[] = [
    {
      id: "produced", label: "Solar", value: amount(total.produced[unit], unit), unit: name,
      change: change(total.produced[unit], previous.produced[unit]), moreIsGood: true,
      detail: `${amount(previous.produced[unit], unit)} ${before}`,
    },
    {
      id: "used", label: "House", value: amount(total.used[unit], unit), unit: name,
      change: change(total.used[unit], previous.used[unit]), moreIsGood: false,
      detail: `${amount(previous.used[unit], unit)} ${before}`,
    },
    {
      id: "balance", label: "Difference", value: signed(balance, unit), unit: name, change: null, moreIsGood: true,
      detail: unit === "ron" ? (balance < 0 ? "paid to the grid" : "earned from the grid") : balance < 0 ? "taken from the grid" : "given to the grid",
    },
    {
      id: "price", label: "Price now", value: amount(r.now.price, "ron"), unit: "RON/kWh",
      change: change(r.now.price, total.price), moreIsGood: false,
      detail: `${amount(total.price, "ron")} on average`,
    },
  ];
  return tiles.map((t) => (
    <button type="button" key={t.id} className="sh-energy-tile" aria-pressed={metric === t.id} onClick={() => choose(t.id)}>
      <span className="sh-energy-label">
        {t.label}
        {t.change !== null && Math.abs(t.change) >= 0.5 && (
          <Badge variant={t.change > 0 === t.moreIsGood ? "success" : "destructive"} appearance="outline" size="sm"
            data-good={t.change > 0 === t.moreIsGood}>
            {t.change > 0 ? <ArrowUp aria-label="up" /> : <ArrowDown aria-label="down" />}
            {Math.min(999, Math.abs(t.change)).toFixed(0)}%
          </Badge>
        )}
      </span>
      <span className="sh-energy-value">{t.value}<small>{t.unit}</small></span>
      <span className="sh-energy-detail">{t.detail}</span>
    </button>
  ));
}

function chartTitle(metric: Metric, unit: Unit, range: EnergyRange) {
  const what = { produced: "Solar", used: "House", balance: "Solar and house", price: "Market price" }[metric];
  if (metric === "price") return `${what}, RON per kWh${range === "today" ? "" : ", average of the day"}`;
  return `${what}, ${unitName(unit)} per ${range === "today" ? "hour" : "day"}`;
}

/** Axis values in steps of 1, 2 or 5 (times a power of ten) that take in every value. */
function ticks(values: number[], fromZero: boolean) {
  const low = Math.min(...values, ...(fromZero ? [0] : [])), high = Math.max(...values, low + 0.01);
  const rough = (high - low) / 4, power = 10 ** Math.floor(Math.log10(rough));
  const step = power * [1, 2, 5, 10].find((n) => n * power >= rough)!;
  const first = Math.floor(low / step), last = Math.ceil(high / step);
  return Array.from({ length: last - first + 1 }, (_, i) => Number(((first + i) * step).toPrecision(6)));
}

const TICK = { fill: "var(--gd-muted)", fontSize: 11 };

/**
 * One line for a total or the price, both lines for the difference. The hour
 * that is not over yet stays out of the lines: it would look like a fall.
 */
function EnergyChart({ r, unit, metric }: { r: EnergyReport; unit: Unit; metric: Metric }) {
  const today = r.range === "today";
  const data = rows(r, unit).map((p) => (p.partial ? { ...p, produced: undefined, used: undefined } : p));
  const series: Series[] = metric === "balance" ? ["produced", "used"] : [metric];
  const empty = metric !== "price" && !data.some((p) => p.used !== undefined);
  const now = r.points.find((p) => p.partial)?.t;
  const scale = ticks(data.flatMap((p) => series.map((k) => p[k]).filter((v) => v !== undefined)), metric !== "price");
  const tick = (t: string) => {
    const d = new Date(t);
    return today ? hour(d) : r.range === "7d" ? weekday(d) : day(d);
  };

  return (
    <figure className="sh-energy-figure" aria-label={chartTitle(metric, unit, r.range)}>
      <figcaption>
        <span>{chartTitle(metric, unit, r.range)}</span>
        {series.length > 1 && (
          <span className="sh-energy-legend">
            {series.map((k) => <span key={k}><i style={{ background: CHART[k].color }} aria-hidden="true" />{CHART[k].label}</span>)}
          </span>
        )}
      </figcaption>
      {empty ? <p className="gd-empty">The first full hour of the day shows here at 01:00</p> : (
        <ChartContainer config={CHART} className="sh-energy-chart">
          <LineChart data={data} margin={{ top: 8, right: 24, left: 0, bottom: 0 }}>
            <CartesianGrid vertical={false} stroke="var(--gd-line)" />
            <XAxis dataKey="t" axisLine={false} tickLine={false} tickMargin={8} tick={TICK} tickFormatter={tick}
              interval={today ? 2 : r.range === "7d" ? 0 : "preserveStartEnd"} minTickGap={24} />
            <YAxis axisLine={false} tickLine={false} tickMargin={4} width={40} tick={TICK}
              ticks={scale} domain={[scale[0], scale[scale.length - 1]]} interval={0} />
            <ChartTooltip isAnimationActive={false} cursor={{ stroke: "var(--gd-muted)" }}
              content={({ active, payload }) => (
                <Readout row={active ? (payload?.[0]?.payload as Row | undefined) : undefined} series={series} unit={unit} today={today} />
              )} />
            {today && metric === "price" && now && (
              <ReferenceLine x={now} stroke="var(--gd-muted)" label={{ value: "Now", position: "insideTopRight", fill: "var(--gd-muted)", fontSize: 11 }} />
            )}
            {series.map((k) => (
              <Line key={k} dataKey={k} type={metric === "price" && today ? "step" : "monotone"} stroke={`var(--color-${k})`}
                strokeWidth={2} strokeLinecap="round" strokeLinejoin="round" isAnimationActive={false}
                dot={r.range === "7d" ? { r: 3, fill: `var(--color-${k})`, strokeWidth: 0 } : false}
                activeDot={{ r: 5, fill: `var(--color-${k})`, stroke: "var(--gd-surface)", strokeWidth: 2 }} />
            ))}
          </LineChart>
        </ChartContainer>
      )}
    </figure>
  );
}

function period(t: string, today: boolean) {
  const d = new Date(t);
  return today ? `${hour(d)}–${hour(new Date(d.getTime() + 3_600_000))}` : `${d.toLocaleDateString("en-GB", { weekday: "long" })}, ${day(d)}`;
}

function Readout({ row, series, unit, today }: { row?: Row; series: Series[]; unit: Unit; today: boolean }) {
  if (!row || series.some((k) => row[k] === undefined)) return null;
  const { produced, used } = row;
  return (
    <div className="sh-energy-readout">
      <strong>{period(row.t, today)}</strong>
      {series.map((k) => (
        <span key={k}>
          <i style={{ background: CHART[k].color }} aria-hidden="true" />{CHART[k].label}
          <b>{k === "price" ? `${amount(row.price, "ron")} RON/kWh` : `${amount(row[k]!, unit)} ${unitName(unit)}`}</b>
        </span>
      ))}
      {series.length > 1 && produced !== undefined && used !== undefined && (
        <span><i aria-hidden="true" />Difference<b>{signed(produced - used, unit)} {unitName(unit)}</b></span>
      )}
    </div>
  );
}

/** What is measured and what is made up, next to the numbers. */
function Sources({ r }: { r: EnergyReport }) {
  const some = r.price_source === "mixed" ? " (some hours simulated)" : "";
  const rate = r.rate_date ? `, BNR rate of ${day(new Date(r.rate_date))}` : "";
  return (
    <p className="sh-energy-sources">
      {r.price_source === "simulated"
        ? `Simulated panels (${r.panels_kwp} kW), household and prices: no market prices for these hours`
        : `Simulated panels (${r.panels_kwp} kW) and household. Market price${some}${rate}, before grid fees and taxes.`}
    </p>
  );
}

function EnergyTable({ r, unit }: { r: EnergyReport; unit: Unit }) {
  const today = r.range === "today";
  const past = rows(r, unit).filter((p) => p.produced !== undefined && p.used !== undefined).reverse();
  const name = unitName(unit);
  return (
    <section className="gd-panel">
      <header className="gd-panel-head"><div><h2>{today ? "By the hour" : "By the day"}</h2></div></header>
      <div className="gd-table-scroll sh-energy-table">
        <table>
          <thead>
            <tr>
              <th scope="col">{today ? "Hour" : "Day"}</th>
              <th scope="col">Solar, {name}</th>
              <th scope="col">House, {name}</th>
              <th scope="col">Difference, {name}</th>
              <th scope="col">RON/kWh</th>
            </tr>
          </thead>
          <tbody>
            {past.map((p) => (
              <tr key={p.t}>
                <td>{period(p.t, today)}{p.partial && ", so far"}</td>
                <td>{amount(p.produced!, unit)}</td>
                <td>{amount(p.used!, unit)}</td>
                <td>{signed(p.produced! - p.used!, unit)}</td>
                <td>{amount(p.price, "ron")}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  );
}
