"use client";

import { useMemo } from "react";
import { StepFigure, type FigStep } from "./StepFigure";

// Simulation of the merge policy in docs/protocol.md ("Compaction, geometric, recorded in the log"):
// tier = bitlen(size / base) / 2 (each tier 4x larger); when the trailing run of adjacent pointers in
// one tier reaches MinMerge (4), they merge into one compaction pointer; a merged pointer may fill the
// next tier and cascade. Sizes are in units of the base pack size and are illustrative.
const MIN_MERGE = 4;
const bitlen = (n: number) => (n <= 0 ? 0 : Math.floor(Math.log2(n)) + 1);
const tierOf = (size: number) => Math.floor(bitlen(Math.floor(size)) / 2);

interface Ptr {
  from: number;
  seq: number;
  size: number;
  kind: "push" | "compaction";
}
interface Snap {
  ptrs: Ptr[];
  note: string;
  title: string;
  fresh?: number;
}

function simulate(): Snap[] {
  let ptrs: Ptr[] = [];
  const out: Snap[] = [];
  let seq = 0;
  const pushOne = () => {
    seq++;
    ptrs = [...ptrs, { from: seq, seq, size: 1, kind: "push" }];
  };
  // history before the figure starts: twelve pushes, already compacted into three tier 1 pointers
  for (let k = 0; k < 12; k++) pushOne();
  ptrs = [0, 1, 2].map((k) => ({ from: k * 4 + 1, seq: k * 4 + 4, size: 4, kind: "compaction" as const }));
  out.push({ ptrs, title: "Starting point", note: "Twelve pushes have already been folded into three compaction pointers of four pushes each. The frontier is at seq 12." });
  const mergeStep = () => {
    // trailing run in the same tier
    const t = tierOf(ptrs[ptrs.length - 1].size);
    let k = ptrs.length;
    while (k > 0 && tierOf(ptrs[k - 1].size) === t) k--;
    const run = ptrs.length - k;
    if (run >= MIN_MERGE) {
      const take = ptrs.slice(ptrs.length - MIN_MERGE);
      const merged: Ptr = { from: take[0].from, seq: take[take.length - 1].seq, size: take.reduce((a, p) => a + p.size, 0), kind: "compaction" };
      ptrs = [...ptrs.slice(0, ptrs.length - MIN_MERGE), merged];
      return merged;
    }
    return null;
  };
  for (let k = 0; k < 6; k++) {
    pushOne();
    const p = ptrs[ptrs.length - 1];
    out.push({ ptrs, title: `PUSH #${p.seq}`, note: `A push is published at seq ${p.seq}. Its pointer lands to the right of the frontier. The trailing run of tier 0 pointers is now ${ptrs.filter((q) => q.kind === "push").length}, below MinMerge = ${MIN_MERGE}.`, fresh: p.seq });
    let m = mergeStep();
    let first = true;
    while (m) {
      out.push({
        ptrs,
        title: first ? `MERGE ${m.from}..${m.seq}` : `CASCADE ${m.from}..${m.seq}`,
        note: first
          ? `Four adjacent tier 0 pointers reached MinMerge. The primary writes a compaction entry whose pack holds only the objects introduced in ${m.from}..${m.seq}, and one CAS replaces the four pointers with one. The frontier moves to ${m.seq}.`
          : `The merged pointer completed a run of four in the next tier (4x larger), so the same step repeats: ${m.from}..${m.seq} becomes a single pointer of size ${m.size}.`,
        fresh: undefined,
      });
      first = false;
      m = mergeStep();
    }
  }
  return out;
}

export function GeoCompaction() {
  const snaps = useMemo(simulate, []);
  const steps: FigStep[] = snaps.map((s) => ({
    title: s.title,
    body: s.note,
    ref: "protocol.md: Compaction (geometric, recorded in the log); design-decisions.md: D15",
  }));
  const render = (i: number) => {
    const s = snaps[i];
    const frontier = Math.max(0, ...s.ptrs.filter((p) => p.kind === "compaction").map((p) => p.seq));
    const maxSize = 16;
    const bw = (size: number) => 22 + Math.sqrt(size / maxSize) * 140;
    let x = 28;
    const bars = s.ptrs.map((p) => {
      const w = bw(p.size);
      const h = 30 + Math.log2(p.size + 1) * 24;
      const r = { p, x, w, h };
      x += w + 6;
      return r;
    });
    const fx = bars.filter((b) => b.p.kind === "compaction").reduce((a, b) => Math.max(a, b.x + b.w + 3), 20);
    return (
      <svg viewBox="0 0 960 330" role="img" aria-label={`Log pointers at step ${i + 1}: ${s.ptrs.length} pointers, frontier at seq ${frontier}`}>
        <text x={28} y={22} style={{ fontSize: 11, fontFamily: "var(--font-sans)", fill: "var(--ink-3)" }}>
          packs on the log, left to right by sequence; bar height and width grow with pack size
        </text>
        {bars.map(({ p, x: bx, w, h }) => (
          <g key={`${p.from}-${p.seq}`}>
            <rect x={bx} y={270 - h} width={w} height={h} rx={3} style={{ fill: p.kind === "compaction" ? "var(--accent)" : "var(--warn)", opacity: p.kind === "compaction" ? 0.85 : 0.95, stroke: s.fresh === p.seq ? "var(--ink)" : "none", strokeWidth: 2 }} />
            <text x={bx + w / 2} y={288} textAnchor="middle" style={{ fontSize: 9.5, fontFamily: "var(--font-mono)", fill: "var(--ink-2)" }}>
              {p.from === p.seq ? `#${p.seq}` : `${p.from}..${p.seq}`}
            </text>
            <text x={bx + w / 2} y={270 - h - 5} textAnchor="middle" style={{ fontSize: 9.5, fontFamily: "var(--font-mono)", fill: "var(--ink-3)" }}>
              {p.size}
            </text>
          </g>
        ))}
        <line x1={fx} x2={fx} y1={36} y2={296} strokeDasharray="4 3" style={{ stroke: "var(--ink)", strokeWidth: 1.5 }} />
        <text x={fx + 6} y={50} style={{ fontSize: 10.5, fontFamily: "var(--font-sans)", fontWeight: 600, fill: "var(--ink)" }}>
          frontier = {frontier}
        </text>
        <g transform="translate(700 36)">
          <rect width={236} height={252} rx={4} style={{ fill: "var(--paper-2)", stroke: "var(--accent)", strokeWidth: 1.25 }} />
          <text x={12} y={20} style={{ fontSize: 12, fontWeight: 600, fontFamily: "var(--font-sans)", fill: "var(--ink)" }}>index.json entries</text>
          <text x={12} y={36} style={{ fontSize: 10, fontFamily: "var(--font-sans)", fill: "var(--ink-3)" }}>{s.ptrs.length} pointers tile [1, {s.ptrs[s.ptrs.length - 1].seq}]</text>
          {[...s.ptrs].reverse().slice(0, 12).map((p, k) => (
            <text key={k} x={12} y={58 + k * 16} style={{ fontSize: 10.5, fontFamily: "var(--font-mono)", fill: p.kind === "compaction" ? "var(--ink)" : "var(--warn)" }}>
              {`${p.kind === "compaction" ? "cmp" : "push"} ${p.from === p.seq ? "#" + p.seq : p.from + ".." + p.seq}  size ${p.size}`}
            </text>
          ))}
        </g>
      </svg>
    );
  };
  return <StepFigure steps={steps} render={render} hint="Arrow keys step through" />;
}
