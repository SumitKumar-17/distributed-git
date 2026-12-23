"use client";

import { fmtNum } from "@/lib/format";

export interface BarItem {
  label: string;
  value: number;
  lo?: number;
  hi?: number;
  note?: string;
  muted?: boolean;
}

function niceMax(v: number): number {
  if (v <= 0) return 1;
  const p = Math.pow(10, Math.floor(Math.log10(v)));
  const m = v / p;
  return (m <= 1 ? 1 : m <= 2 ? 2 : m <= 5 ? 5 : 10) * p;
}

/** Horizontal bars with a min to max range and the value written at the end of each bar. */
export function BarChart({ items, unit, title }: { items: BarItem[]; unit: string; title: string }) {
  const W = 760;
  const left = 210;
  const right = 90;
  const rowH = 40;
  const top = 8;
  const max = niceMax(Math.max(...items.map((i) => i.hi ?? i.value), 0));
  const X = (v: number) => left + (v / max) * (W - left - right);
  const H = top + items.length * rowH + 34;
  const ticks = [0, 0.25, 0.5, 0.75, 1].map((t) => t * max);
  return (
    <svg viewBox={`0 0 ${W} ${H}`} role="img" aria-label={title} style={{ width: "100%", height: "auto", fontFamily: "var(--font-sans)" }}>
      {ticks.map((t) => (
        <g key={t}>
          <line x1={X(t)} x2={X(t)} y1={top} y2={top + items.length * rowH} style={{ stroke: "var(--rule-2)" }} />
          <text x={X(t)} y={H - 14} textAnchor="middle" style={{ fontSize: 10, fill: "var(--ink-3)", fontFamily: "var(--font-mono)" }}>{fmtNum(t, 2)}</text>
        </g>
      ))}
      <text x={X(max)} y={H - 2} textAnchor="end" style={{ fontSize: 10.5, fill: "var(--ink-3)" }}>{unit}</text>
      {items.map((it, i) => {
        const y = top + i * rowH;
        return (
          <g key={it.label}>
            <text x={left - 10} y={y + 20} textAnchor="end" style={{ fontSize: 12, fill: "var(--ink)" }}>{it.label}</text>
            {it.note && <text x={left - 10} y={y + 33} textAnchor="end" style={{ fontSize: 9.5, fill: "var(--ink-3)" }}>{it.note}</text>}
            <rect x={left} y={y + 8} width={Math.max(X(it.value) - left, 1)} height={18} rx={2} style={{ fill: it.muted ? "var(--ink-3)" : "var(--accent)", opacity: it.muted ? 0.55 : 0.9 }} />
            {it.lo !== undefined && it.hi !== undefined && (
              <g style={{ stroke: "var(--ink)", strokeWidth: 1.25 }}>
                <line x1={X(it.lo)} x2={X(it.hi)} y1={y + 17} y2={y + 17} />
                <line x1={X(it.lo)} x2={X(it.lo)} y1={y + 12} y2={y + 22} />
                <line x1={X(it.hi)} x2={X(it.hi)} y1={y + 12} y2={y + 22} />
              </g>
            )}
            <text x={X(it.hi ?? it.value) + 8} y={y + 21} style={{ fontSize: 12, fill: "var(--ink)", fontFamily: "var(--font-mono)" }}>{fmtNum(it.value)}</text>
          </g>
        );
      })}
    </svg>
  );
}

export interface Series {
  id: string;
  label: string;
  points: { x: number; y: number; lo?: number; hi?: number }[];
  dashed?: boolean;
  tone: number; // index into palette
}
const PALETTE = ["var(--accent)", "var(--warn)", "var(--ok)", "var(--fault)", "var(--ink-2)", "var(--ink-3)"];

/** Line chart with direct end labels, optional log x axis and min to max whiskers. */
export function LineChart({ series, xLabel, yLabel, logX, title }: { series: Series[]; xLabel: string; yLabel: string; logX?: boolean; title: string }) {
  const W = 520;
  const H = 300;
  const L = 58;
  const R = 120;
  const T = 14;
  const B = 44;
  const xs = series.flatMap((s) => s.points.map((p) => p.x));
  const ymax = niceMax(Math.max(...series.flatMap((s) => s.points.map((p) => p.hi ?? p.y)), 0));
  const xmin = logX ? Math.max(Math.min(...xs, 1), 1) : 0;
  const xmax = Math.max(...xs, 1);
  const fx = (x: number) => (logX ? Math.log(Math.max(x, 1) / xmin) / Math.log(xmax / xmin || 2) : (x - xmin) / (xmax - xmin || 1));
  const X = (x: number) => L + fx(x) * (W - L - R);
  const Y = (y: number) => T + (1 - y / ymax) * (H - T - B);
  const xt = Array.from(new Set(xs)).sort((a, b) => a - b);
  // end labels, pushed apart so direct labels never overlap
  const ends = series
    .map((s) => ({ id: s.id, y: Y([...s.points].sort((a, b) => a.x - b.x).slice(-1)[0]?.y ?? 0) }))
    .sort((a, b) => a.y - b.y);
  for (let i = 1; i < ends.length; i++) if (ends[i].y - ends[i - 1].y < 13) ends[i].y = ends[i - 1].y + 13;
  const labelY = new Map(ends.map((e) => [e.id, e.y]));
  return (
    <svg viewBox={`0 0 ${W} ${H}`} role="img" aria-label={title} style={{ width: "100%", height: "auto", fontFamily: "var(--font-sans)" }}>
      {[0, 0.25, 0.5, 0.75, 1].map((t) => (
        <g key={t}>
          <line x1={L} x2={W - R} y1={Y(t * ymax)} y2={Y(t * ymax)} style={{ stroke: "var(--rule-2)" }} />
          <text x={L - 6} y={Y(t * ymax) + 3} textAnchor="end" style={{ fontSize: 10, fill: "var(--ink-3)", fontFamily: "var(--font-mono)" }}>{fmtNum(t * ymax, 2)}</text>
        </g>
      ))}
      <line x1={L} x2={W - R} y1={Y(0)} y2={Y(0)} style={{ stroke: "var(--ink-3)" }} />
      {xt.map((x) => (
        <text key={x} x={X(x)} y={H - B + 14} textAnchor="middle" style={{ fontSize: 10, fill: "var(--ink-3)", fontFamily: "var(--font-mono)" }}>{x}</text>
      ))}
      <text x={(L + W - R) / 2} y={H - 8} textAnchor="middle" style={{ fontSize: 11, fill: "var(--ink-2)" }}>{xLabel}{logX ? " (log scale)" : ""}</text>
      <text transform={`translate(12 ${(T + H - B) / 2}) rotate(-90)`} textAnchor="middle" style={{ fontSize: 11, fill: "var(--ink-2)" }}>{yLabel}</text>
      {series.map((s) => {
        const c = PALETTE[s.tone % PALETTE.length];
        const mine = labelY.get(s.id);
        const pts = [...s.points].sort((a, b) => a.x - b.x);
        const last = pts[pts.length - 1];
        return (
          <g key={s.id}>
            <polyline fill="none" points={pts.map((p) => `${X(p.x)},${Y(p.y)}`).join(" ")} style={{ stroke: c, strokeWidth: 2, strokeDasharray: s.dashed ? "5 4" : undefined }} />
            {pts.map((p) => (
              <g key={p.x}>
                {p.lo !== undefined && p.hi !== undefined && <line x1={X(p.x)} x2={X(p.x)} y1={Y(p.lo)} y2={Y(p.hi)} style={{ stroke: c, strokeWidth: 1 }} />}
                <circle cx={X(p.x)} cy={Y(p.y)} r={3} style={{ fill: s.dashed ? "var(--paper)" : c, stroke: c, strokeWidth: 1.5 }} />
              </g>
            ))}
            {last && <text x={X(last.x) + 8} y={(mine ?? Y(last.y)) + 4} style={{ fontSize: 10.5, fill: c, fontWeight: 600 }}>{s.label}</text>}
          </g>
        );
      })}
    </svg>
  );
}
