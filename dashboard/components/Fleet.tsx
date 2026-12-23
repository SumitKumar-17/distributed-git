"use client";

import { StepFigure, type FigStep } from "./StepFigure";

// Illustrative fleet. Placement uses real rendezvous hashing (FNV-1a over "repo|node"), the same idea as
// design-decisions.md D10, but the repositories, hotness and idle times are invented for the figure.
const NODES = Array.from({ length: 8 }, (_, i) => `n${i + 1}`);
const REPOS = [
  { id: "r1", copies: 5, hue: 205, hot: true },
  { id: "r2", copies: 3, hue: 150, hot: true },
  { id: "r3", copies: 2, hue: 40, hot: false },
  { id: "r4", copies: 1, hue: 285, hot: false },
  { id: "r5", copies: 1, hue: 15, hot: false },
  { id: "r6", copies: 1, hue: 330, hot: false },
  { id: "r7", copies: 2, hue: 95, hot: false },
];

function fnv(s: string) {
  let h = 0x811c9dc5;
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i);
    h = Math.imul(h, 0x01000193) >>> 0;
  }
  return h >>> 0;
}
const rank = (repo: string) => NODES.map((n, i) => ({ i, w: fnv(`${repo}|${n}`) })).sort((a, b) => b.w - a.w).map((x) => x.i);
const PLACE = new Map(REPOS.map((r) => [r.id, rank(r.id).slice(0, r.copies)]));

interface St {
  evicted: Set<string>;
  idle: Set<string>;
  dead: number | null;
  remat: { repo: string; node: number } | null;
  count: number;
}
const IDLE = new Set(["r5", "r6", "r4"]);
function state(i: number): St {
  const a = (repo: string) => PLACE.get(repo)![0];
  switch (i) {
    case 0:
    case 1:
      return { evicted: new Set(), idle: new Set(), dead: null, remat: null, count: 0 };
    case 2:
      return { evicted: new Set(), idle: IDLE, dead: null, remat: null, count: 0 };
    case 3:
      return { evicted: IDLE, idle: IDLE, dead: null, remat: null, count: 0 };
    case 4:
      return { evicted: new Set(["r4", "r6"]), idle: new Set(["r4", "r6"]), dead: null, remat: { repo: "r5", node: a("r5") }, count: 1 };
    default:
      return { evicted: new Set(["r4", "r6"]), idle: new Set(["r4", "r6"]), dead: a("r2"), remat: null, count: 1 };
  }
}

const steps: FigStep[] = [
  { title: "Repositories are a cache on the nodes", body: "Eight nodes sit over one object store. Each node holds local bare repositories for the repos placed on it. Placement is rendezvous hashing, so a repo's copies are its top-ranked nodes and no routing table exists.", ref: "architecture.md: Components; design-decisions.md: D10" },
  { title: "Hot repositories fan out, cold ones stay small", body: "A busy repository can have many replicas to spread reads; a tiny one needs a single copy. Because durability comes from the object store, the number of copies is a performance choice, not a safety floor.", ref: "research-notes.md: 4. Replication" },
  { title: "Some repositories go idle", body: "No pushes or fetches have touched r4, r5 and r6 for a while. Keeping their bare repos on local disk wastes space that active repos could use.", ref: "research-notes.md: 4. Replication (idle repos are evicted)" },
  { title: "Idle repositories are evicted", body: "Nodes delete the local copies. Nothing is lost: the object store still holds each repo's full log. Eviction is a local decision and needs no coordination.", ref: "architecture.md: Guarantees, any node can be deleted and rebuilt" },
  { title: "A request rematerializes a repo", body: "A fetch for r5 arrives at its preferred node, which no longer has it. The node reads the index, applies the compaction pointers and entries, verifies refs, and then serves. The first request is slower; later ones hit local disk.", ref: "architecture.md: Recovery; protocol.md: Compaction" },
  { title: "Losing a node is a cache miss", body: "If a node dies, its repos are rematerialized on demand on the next ranked nodes. Other nodes, and the data, are unaffected.", ref: "design-decisions.md: D10; architecture.md: Guarantees" },
];

export function Fleet() {
  const W = 960;
  const render = (i: number) => {
    const st = state(i);
    const nodeW = 104;
    const gap = (W - 40 - nodeW * 8) / 7;
    const nx = (n: number) => 20 + n * (nodeW + gap);
    const focus = i === 1 ? new Set(["r1", "r2"]) : null;
    return (
      <svg viewBox="0 0 960 400" role="img" aria-label={`Fleet of eight nodes at step ${i + 1}`}>
        <rect x={20} y={20} width={920} height={50} rx={4} style={{ fill: "var(--paper-2)", stroke: "var(--accent)", strokeWidth: i === 3 || i === 5 ? 2.25 : 1.25 }} />
        <text x={36} y={42} style={{ fontSize: 13, fontWeight: 600, fontFamily: "var(--font-sans)", fill: "var(--ink)" }}>Object store</text>
        <text x={36} y={59} style={{ fontSize: 10.5, fontFamily: "var(--font-sans)", fill: "var(--ink-3)" }}>every repository, complete log, durable. Unchanged by node-local eviction.</text>
        {NODES.map((n, ni) => {
          const dead = st.dead === ni;
          const tiles = REPOS.filter((r) => PLACE.get(r.id)!.includes(ni));
          return (
            <g key={n} opacity={dead ? 0.55 : 1}>
              <line x1={nx(ni) + nodeW / 2} x2={nx(ni) + nodeW / 2} y1={70} y2={130} className="d-edge dashed" />
              <rect x={nx(ni)} y={130} width={nodeW} height={236} rx={4} style={{ fill: "var(--paper)", stroke: dead ? "var(--fault)" : "var(--ink-3)", strokeWidth: dead ? 2.25 : 1.25 }} />
              <text x={nx(ni) + 10} y={150} style={{ fontSize: 12, fontWeight: 600, fontFamily: "var(--font-sans)", fill: "var(--ink)" }}>{n}{dead ? " (down)" : ""}</text>
              {tiles.map((r, k) => {
                const gone = st.evicted.has(r.id) || dead;
                const act = !gone && !st.idle.has(r.id) && i >= 1 && r.hot;
                const re = st.remat && st.remat.repo === r.id && st.remat.node === ni;
                const dim = focus && !focus.has(r.id);
                const col = `hsl(${r.hue} 55% 48%)`;
                return (
                  <g key={r.id} opacity={dim ? 0.25 : 1}>
                    <rect x={nx(ni) + 8} y={162 + k * 32} width={nodeW - 16} height={24} rx={3} style={{ fill: gone && !re ? "none" : col, stroke: col, strokeWidth: re ? 3 : 1.5, strokeDasharray: gone && !re ? "3 3" : undefined, opacity: gone && !re ? 0.7 : 0.9 }} />
                    <text x={nx(ni) + 18} y={178 + k * 32} style={{ fontSize: 10.5, fontFamily: "var(--font-mono)", fill: gone && !re ? "var(--ink-3)" : "#fff" }}>{r.id}{gone && !re ? " evicted" : ""}</text>
                    {act && <circle cx={nx(ni) + nodeW - 18} cy={174 + k * 32} r={3.5} style={{ fill: "#fff" }}><animate attributeName="opacity" values="1;0.2;1" dur="1.6s" repeatCount="indefinite" /></circle>}
                    {st.idle.has(r.id) && !gone && <text x={nx(ni) + nodeW - 14} y={178 + k * 32} textAnchor="end" style={{ fontSize: 9, fontFamily: "var(--font-mono)", fill: "#fff" }}>idle</text>}
                  </g>
                );
              })}
              {st.remat && st.remat.node === ni && (
                <path d={`M${nx(ni) + nodeW / 2} 70 L${nx(ni) + nodeW / 2} 130`} className="d-edge active" markerEnd="none" />
              )}
            </g>
          );
        })}
        <text x={20} y={388} style={{ fontSize: 11, fontFamily: "var(--font-mono)", fill: "var(--ink-2)" }}>rematerializations so far: {st.count}</text>
        <text x={940} y={388} textAnchor="end" style={{ fontSize: 10.5, fontFamily: "var(--font-sans)", fill: "var(--ink-3)" }}>illustrative fleet, not live data. Placement uses real rendezvous hashing.</text>
      </svg>
    );
  };
  return <StepFigure steps={steps} render={render} hint="Arrow keys step through" />;
}
