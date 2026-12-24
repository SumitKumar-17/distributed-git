"use client";

import { useMemo } from "react";
import { StepFigure, type FigStep } from "./StepFigure";

// Simulation of the merge rule in docs/protocol.md ("Compaction, geometric, recorded in the log") and D15,
// the same rule as internal/compaction plan(): scanning from the newest pointer, find the rightmost pointer i
// with at least MIN_MERGE pointers starting at it whose size is below RATIO times the sum of the sizes after it,
// and merge [i, end). Repeat until no pointer qualifies. Push sizes below are illustrative units, not measurements.
const MIN_MERGE = 4;
const RATIO = 1 / 3;
const PUSH_SIZES = [1, 1, 1, 1, 1, 2, 1, 1, 1, 3, 1, 1, 1, 1];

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

function plan(ptrs: Ptr[]): { i: number; tail: number } | null {
  let tail = 0;
  for (let k = ptrs.length - 1; k >= 0; k--) {
    if (ptrs.length - k >= MIN_MERGE && ptrs[k].size < RATIO * tail) return { i: k, tail };
    tail += ptrs[k].size;
  }
  return null;
}

function simulate(): Snap[] {
  let ptrs: Ptr[] = [];
  const out: Snap[] = [{ ptrs, title: "Empty log", note: "No pushes yet. Each push adds one pointer. After every push the compactor applies the merge rule until nothing qualifies." }];
  let seq = 0;
  for (const size of PUSH_SIZES) {
    seq++;
    ptrs = [...ptrs, { from: seq, seq, size, kind: "push" }];
    out.push({
      ptrs,
      title: `PUSH #${seq}`,
      note: `A push of size ${size} is published at seq ${seq}, so its pointer lands to the right of the frontier. The merge rule is checked: ${ptrs.length >= MIN_MERGE ? "at least four pointers exist, but" : "fewer than MinMerge = 4 pointers exist, so"} ${plan(ptrs) ? "a pointer qualifies." : "nothing qualifies yet."}`,
      fresh: seq,
    });
    let first = true;
    for (let m = plan(ptrs); m; m = plan(ptrs)) {
      const take = ptrs.slice(m.i);
      const merged: Ptr = { from: take[0].from, seq: take[take.length - 1].seq, size: take.reduce((a, p) => a + p.size, 0), kind: "compaction" };
      const head = ptrs[m.i].size;
      ptrs = [...ptrs.slice(0, m.i), merged];
      out.push({
        ptrs,
        title: `${first ? "MERGE" : "MERGE AGAIN"} ${merged.from}..${merged.seq}`,
        note: `Pointer ${take[0].from === take[0].seq ? "#" + take[0].seq : take[0].from + ".." + take[0].seq} has size ${head}, below 1/3 of the ${m.tail} that follows it, and ${take.length} pointers start there. The compactor writes one compaction entry whose pack holds only the objects introduced in ${merged.from}..${merged.seq}, and one CAS replaces the ${take.length} pointers with one. The frontier moves to ${merged.seq}.`,
      });
      first = false;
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
    const maxSize = 24;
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
          <text x={12} y={36} style={{ fontSize: 10, fontFamily: "var(--font-sans)", fill: "var(--ink-3)" }}>{s.ptrs.length ? `${s.ptrs.length} pointer${s.ptrs.length === 1 ? "" : "s"} tile [1, ${s.ptrs[s.ptrs.length - 1].seq}]` : "no pointers"}</text>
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
