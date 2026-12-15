// Small single-axis line charts: one measure per chart (never two
// y-scales), 2px lines, a hairline grid, a crosshair tooltip and a data
// table for screen readers.
import { useState } from "preact/hooks";
import { api, fmt, plural } from "./lib";
import type { Sample } from "./model";
import { Empty, ErrorBox, Panel, Skeleton, cx, useLoad } from "./ui";

type Series = { name: string; slot: 1 | 2; points: [number, number][] };
type ChartProps = { title: string; series: Series[]; format: (v: number) => string; from: number; to: number; bucket: number; ref?: { value: number; label: string } | null };

// Series inks, validated with the dataviz palette checker against both
// grounds: slot 1 is the rail magenta, slot 2 the map blue.
const slotStroke = { 1: "stroke-chart-1", 2: "stroke-chart-2" } as const;
const slotFill = { 1: "fill-chart-1", 2: "fill-chart-2" } as const;
// Swatch repeats a series' line form (solid or dashed) for legends and
// tooltips, so the series are told apart without colour too.
const Swatch = ({ slot }: { slot: 1 | 2 }) => (
  <svg width="18" height="4" viewBox="0 0 18 4" aria-hidden="true" class="inline-block">
    <line x1="0" x2="18" y1="2" y2="2" stroke-width="2.5" stroke-dasharray={slot === 2 ? "5 3" : undefined} class={slotStroke[slot]} />
  </svg>
);

function niceMax(v: number) {
  if (v <= 0) return 1;
  const p = 10 ** Math.floor(Math.log10(v));
  for (const m of [1, 1.2, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10]) if (m * p >= v) return m * p;
  return 10 * p;
}

const timeLabel = (t: number, span: number) =>
  new Date(t * 1000).toLocaleString([], span > 86400 ? { weekday: "short", hour: "2-digit", minute: "2-digit" } : { hour: "2-digit", minute: "2-digit" });

export function LineChart(o: ChartProps) {
  const W = 640, H = 180, L = 64, R = o.series.length > 1 ? 44 : 12, T = 14, B = 26;
  const pw = W - L - R, ph = H - T - B;
  const span = o.to - o.from;
  const all = o.series.flatMap((x) => x.points.map((p) => p[1]));
  const top = niceMax(Math.max(o.ref?.value || 0, ...all, 0) * 1.08);
  const X = (t: number) => L + ((t - o.from) / span) * pw;
  const Y = (v: number) => T + ph - (v / top) * ph;
  const [hover, setHover] = useState<{ t: number; px: number } | null>(null);

  // Break the line across gaps (parceld was down, or nothing was running).
  const path = (pts: [number, number][]) => {
    let d = "", prev: number | null = null;
    for (const [t, v] of pts) {
      d += (prev != null && t - prev <= o.bucket * 2.5 ? "L" : "M") + X(t).toFixed(1) + " " + Y(v).toFixed(1);
      prev = t;
    }
    return d;
  };
  let ends = o.series.length > 1 ? o.series.filter((x) => x.points.length).map((x) => ({ x, p: x.points[x.points.length - 1] })) : [];
  if (ends.length === 2 && Math.abs(Y(ends[0].p[1]) - Y(ends[1].p[1])) < 12) ends = []; // too close: legend carries names

  const times = [...new Set(o.series.flatMap((x) => x.points.map((p) => p[0])))].sort((a, b) => a - b);
  const move = (ev: PointerEvent) => {
    if (!times.length) return;
    const box = (ev.currentTarget as SVGElement).ownerSVGElement!.getBoundingClientRect();
    const t = o.from + (((ev.clientX - box.left) / box.width) * W - L) / pw * span;
    const near = times.reduce((a, b) => (Math.abs(b - t) < Math.abs(a - t) ? b : a));
    setHover({ t: near, px: (X(near) / W) * box.width });
  };
  const latest = (x: Series) => (x.points.length ? o.format(x.points[x.points.length - 1][1]) : "–");

  return (
    <Panel class="min-w-0">
      <div class="flex items-baseline gap-3">
        <h3 class="font-bold">{o.title}</h3>
        <span class="ml-auto text-sm text-mute tabular-nums">{o.series.map((x) => (o.series.length > 1 ? `${x.name} ${latest(x)}` : latest(x))).join(" · ")}</span>
      </div>
      {o.series.length > 1 && (
        <div class="mt-1 flex gap-4 text-xs text-mute">
          {o.series.map((x) => (
            <span class="inline-flex items-center gap-1.5">
              <Swatch slot={x.slot} />
              {x.name}
            </span>
          ))}
        </div>
      )}
      <div class="relative mt-2">
        <svg viewBox={`0 0 ${W} ${H}`} role="img" aria-label={`${o.title} chart`} class="block w-full overflow-visible">
          {[0, 0.5, 1].map((f) => {
            const y = T + ph - f * ph;
            return (
              <g>
                <line x1={L} x2={L + pw} y1={y} y2={y} class="stroke-line" stroke-width="1" />
                <text x={L - 8} y={y + 4} text-anchor="end" class="fill-mute text-[13px]">
                  {o.format(top * f)}
                </text>
              </g>
            );
          })}
          {o.ref?.value ? (
            <g>
              <line x1={L} x2={L + pw} y1={Y(o.ref.value)} y2={Y(o.ref.value)} class="stroke-ink-2" stroke-width="1" stroke-dasharray="4 4" />
              <text x={L + pw} y={Y(o.ref.value) - 5} text-anchor="end" class="fill-ink-2 text-[13px]">
                {o.ref.label} {o.format(o.ref.value)}
              </text>
            </g>
          ) : null}
          {o.series.map((x) => (
            <path d={path(x.points)} fill="none" stroke-width="2" stroke-linejoin="round" stroke-linecap={x.slot === 2 ? "butt" : "round"} stroke-dasharray={x.slot === 2 ? "6 4" : undefined} class={slotStroke[x.slot]} />
          ))}
          {ends.map(({ x, p }) => (
            <text x={X(p[0]) + 6} y={Y(p[1]) + 4} class="fill-ink-2 text-[13px]">
              {x.name}
            </text>
          ))}
          {[o.from, o.from + span / 2, o.to].map((t, i) => (
            <text x={X(t)} y={H - 6} text-anchor={(["start", "middle", "end"] as const)[i]} class="fill-mute text-[13px]">
              {timeLabel(t, span)}
            </text>
          ))}
          {hover && (
            <g>
              <line x1={X(hover.t)} x2={X(hover.t)} y1={T} y2={T + ph} class="stroke-mute" stroke-width="1" />
              {o.series.map((x) => {
                const p = x.points.find((q) => q[0] === hover.t);
                return p ? <circle cx={X(p[0])} cy={Y(p[1])} r="4" class={cx(slotFill[x.slot], "stroke-ground")} stroke-width="2" /> : null;
              })}
            </g>
          )}
          <rect x={L} y={T} width={pw} height={ph} fill="transparent" onPointerMove={move} onPointerLeave={() => setHover(null)} />
        </svg>
        {hover && (
          <div
            class="pointer-events-none absolute top-1 z-10 min-w-[9rem] rounded-md bg-plate px-3 py-2 text-xs text-plate-ink shadow-[0_4px_14px_rgb(20_22_28/0.25)]"
            style={{ left: `${Math.max(0, hover.px + 12)}px` }}
          >
            <div class="text-plate-mute">{new Date(hover.t * 1000).toLocaleString()}</div>
            {o.series.map((x) => {
              const p = x.points.find((q) => q[0] === hover.t);
              return p ? (
                <div class="flex items-center gap-1.5">
                  {o.series.length > 1 && <Swatch slot={x.slot} />}
                  {o.series.length > 1 && x.name} <b class="tabular-nums">{o.format(p[1])}</b>
                </div>
              ) : null;
            })}
          </div>
        )}
      </div>
      <details class="mt-2 text-sm">
        <summary class="cursor-pointer text-mute hover:text-ink">Show as a table</summary>
        <div class="mt-2 max-h-56 overflow-auto">
          <table class="w-full text-xs tabular-nums">
            <thead>
              <tr class="text-left text-mute">
                <th class="py-1 pr-4 font-semibold">Time</th>
                {o.series.map((x) => (
                  <th class="py-1 pr-4 font-semibold">{x.name}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {times
                .slice()
                .reverse()
                .map((t) => (
                  <tr class="border-t border-line">
                    <td class="py-1 pr-4">{new Date(t * 1000).toLocaleString()}</td>
                    {o.series.map((x) => {
                      const p = x.points.find((q) => q[0] === t);
                      return <td class="py-1 pr-4">{p ? o.format(p[1]) : "–"}</td>;
                    })}
                  </tr>
                ))}
            </tbody>
          </table>
        </div>
      </details>
    </Panel>
  );
}

const RANGES = { "1h": [3600, "Last hour"], "6h": [21600, "6 hours"], "24h": [86400, "24 hours"], "7d": [604800, "7 days"] } as const;
type Range = keyof typeof RANGES;

// Usage shows a scope's charts with a range picker, refreshing every
// minute while open.
export function Usage({ scope, ref, cpus }: { scope: "host" | "project" | "service"; ref?: string; cpus?: number }) {
  const [range, setRange] = useState<Range>(((sessionStorage.getItem("parcel.range") as Range) in RANGES ? sessionStorage.getItem("parcel.range") : "1h") as Range);
  const q = new URLSearchParams({ scope, range });
  if (ref) q.set("ref", ref);
  const { data: m, error, reload } = useLoad(() => api<{ points: Sample[]; bucket_seconds: number }>("GET", `/metrics?${q}`), [scope, ref, range], () => 60000);

  const picker = (
    <div class="inline-flex rounded-md border border-line-strong p-0.5" role="group" aria-label="Time range">
      {(Object.keys(RANGES) as Range[]).map((r) => (
        <button
          type="button"
          aria-pressed={r === range}
          onClick={() => {
            setRange(r);
            sessionStorage.setItem("parcel.range", r);
          }}
          class={cx("rounded-[5px] px-3 py-1 text-sm font-semibold", r === range ? "bg-ink text-ground" : "text-ink-2 hover:bg-sheet")}
        >
          {RANGES[r][1]}
        </button>
      ))}
    </div>
  );

  let body;
  if (error) body = <ErrorBox error={error} retry={reload} />;
  else if (!m) body = <Skeleton rows={2} />;
  else if (!m.points.length)
    body = <Empty title="Nothing recorded in this period">{scope === "host" ? "Parcel records usage every minute; check back shortly." : "Nothing was running during this time."}</Empty>;
  else {
    const to = Math.floor(Date.now() / 1000);
    const base = { from: to - RANGES[range][0], to, bucket: m.bucket_seconds };
    const pts = (f: (p: Sample) => number) => m.points.map((p) => [p.ts, f(p)] as [number, number]);
    const last = m.points[m.points.length - 1];
    const restarts = m.points.reduce((a, p) => a + p.restarts, 0);
    // Host CPU and memory come from Linux's /proc; elsewhere only disk is known.
    const hostBlind = scope === "host" && m.points.every((p) => !p.mem_limit);
    body = (
      <div class="grid gap-4 xl:grid-cols-2">
        {restarts > 0 && (
          <div class="rounded-lg border border-fail bg-fail-wash px-5 py-3 text-sm text-fail-ink xl:col-span-2">
            {plural(restarts, "container restart")} in this period. A container that keeps restarting is usually crashing on start; check its logs.
          </div>
        )}
        {hostBlind ? (
          <Panel class="text-sm text-mute xl:col-span-2">This operating system doesn't report the machine's CPU and memory. Apps and databases still report theirs.</Panel>
        ) : (
          <>
            <LineChart
              {...base}
              title={scope === "host" ? "Processor (cores busy)" : "Processor (cores)"}
              format={fmt.cores}
              series={[{ name: "CPU", slot: 1, points: pts((p) => p.cpu) }]}
              ref={cpus ? { value: cpus, label: "all" } : null}
            />
            <LineChart
              {...base}
              title="Memory"
              format={fmt.bytes}
              series={[{ name: "Memory", slot: 1, points: pts((p) => p.mem_bytes) }]}
              ref={last.mem_limit ? { value: last.mem_limit, label: scope === "host" ? "total" : "limit" } : null}
            />
          </>
        )}
        {scope === "host" ? (
          <LineChart
            {...base}
            title="Storage used"
            format={fmt.bytes}
            series={[{ name: "Disk", slot: 1, points: pts((p) => p.disk_used) }]}
            ref={last.disk_total ? { value: last.disk_total, label: "size" } : null}
          />
        ) : (
          <LineChart
            {...base}
            title="Network"
            format={fmt.rate}
            series={[
              { name: "In", slot: 1, points: pts((p) => p.net_rx) },
              { name: "Out", slot: 2, points: pts((p) => p.net_tx) },
            ]}
          />
        )}
      </div>
    );
  }
  return (
    <div>
      <div class="mb-4 flex flex-wrap items-center gap-3">
        {picker}
        <span class="text-sm text-mute">Sampled every minute.</span>
      </div>
      {body}
    </div>
  );
}
