"use client";

import { useMemo, useState } from "react";

type Obj = { id: string; kind: "commit" | "tree" | "blob"; kids: string[]; size: number };

// A small illustrative repository: three commits, nested trees, shared blobs.
const OBJS: Obj[] = [
  { id: "c3", kind: "commit", kids: ["c2", "t3"], size: 240 },
  { id: "c2", kind: "commit", kids: ["c1", "t2"], size: 236 },
  { id: "c1", kind: "commit", kids: ["t1"], size: 180 },
  { id: "t3", kind: "tree", kids: ["readme", "s3"], size: 96 },
  { id: "t2", kind: "tree", kids: ["readme", "s2"], size: 96 },
  { id: "t1", kind: "tree", kids: ["readme", "s1"], size: 96 },
  { id: "s3", kind: "tree", kids: ["main3", "util"], size: 74 },
  { id: "s2", kind: "tree", kids: ["main2", "util"], size: 74 },
  { id: "s1", kind: "tree", kids: ["main1"], size: 40 },
  { id: "readme", kind: "blob", kids: [], size: 310 },
  { id: "util", kind: "blob", kids: [], size: 620 },
  { id: "main3", kind: "blob", kids: [], size: 880 },
  { id: "main2", kind: "blob", kids: [], size: 840 },
  { id: "main1", kind: "blob", kids: [], size: 800 },
];
const byId = new Map(OBJS.map((o) => [o.id, o]));

function levels() {
  const lv = new Map<string, number>([["c3", 0]]);
  const q = ["c3"];
  while (q.length) {
    const id = q.shift()!;
    for (const k of byId.get(id)!.kids) if (!lv.has(k)) (lv.set(k, lv.get(id)! + 1), q.push(k));
  }
  return lv;
}
const LV = levels();
const maxLv = Math.max(...LV.values());
const POS = new Map<string, [number, number]>();
{
  const cols = new Map<number, string[]>();
  for (const o of OBJS) cols.set(LV.get(o.id)!, [...(cols.get(LV.get(o.id)!) ?? []), o.id]);
  for (const [l, ids] of cols) ids.forEach((id, k) => POS.set(id, [44 + l * 88, 30 + (k + 0.5) * (300 / ids.length) - 14]));
}
const kindFill: Record<Obj["kind"], string> = { commit: "var(--accent)", tree: "var(--warn)", blob: "var(--ok)" };

export function DagWalk() {
  const [mode, setMode] = useState<"kv" | "pack">("kv");
  const [n, setN] = useState(0);
  // BFS order is what a client discovers; each id is unknown until its parent was fetched.
  const order = useMemo(() => {
    const seen = new Set(["c3"]);
    const out: string[] = [];
    const q = ["c3"];
    while (q.length) {
      const id = q.shift()!;
      out.push(id);
      for (const k of byId.get(id)!.kids) if (!seen.has(k)) (seen.add(k), q.push(k));
    }
    return out;
  }, []);
  const fetched = mode === "pack" ? order.length : n;
  const done = new Set(order.slice(0, fetched));
  const known = new Set<string>(["c3"]);
  for (const id of done) byId.get(id)!.kids.forEach((k) => known.add(k));
  const lvFetched = new Set(order.slice(0, fetched).map((id) => LV.get(id)!)).size;
  const roundTrips = mode === "pack" ? 1 : fetched;
  const log = order.slice(Math.max(0, fetched - 6), fetched).reverse();
  return (
    <div className="diagram">
      <div style={{ padding: "0.6rem 0.8rem", borderBottom: "1px solid var(--rule)", background: "var(--paper-2)", display: "flex", gap: "0.5rem", flexWrap: "wrap", alignItems: "center" }}>
        <div role="group" aria-label="Transport" style={{ display: "flex", gap: "0.25rem" }}>
          <button className="btn" aria-pressed={mode === "kv"} style={mode === "kv" ? { borderColor: "var(--accent)", color: "var(--accent)" } : undefined} onClick={() => { setMode("kv"); setN(0); }}>
            Object-per-key store
          </button>
          <button className="btn" aria-pressed={mode === "pack"} style={mode === "pack" ? { borderColor: "var(--accent)", color: "var(--accent)" } : undefined} onClick={() => setMode("pack")}>
            Packfile
          </button>
        </div>
        <button className="btn primary" disabled={mode === "pack" || n >= order.length} onClick={() => setN(n + 1)}>
          Fetch next object
        </button>
        <button className="btn" disabled={mode === "pack" || n >= order.length} onClick={() => setN(order.length)}>
          Walk to end
        </button>
        <button className="btn" onClick={() => setN(0)} disabled={mode === "pack" || n === 0}>
          Reset
        </button>
      </div>
      <div className="stage" style={{ display: "grid", gridTemplateColumns: "minmax(0,1.5fr) minmax(0,1fr)" }}>
        <svg viewBox="0 0 560 340" role="img" aria-label={`Commit graph with ${fetched} of ${OBJS.length} objects fetched`} style={{ minWidth: 0 }}>
          {OBJS.flatMap((o) => o.kids.map((k) => {
            const [x1, y1] = POS.get(o.id)!;
            const [x2, y2] = POS.get(k)!;
            const lit = done.has(o.id);
            return <path key={o.id + k} d={`M${x1 + 36} ${y1 + 14} C${x1 + 62} ${y1 + 14},${x2 - 26} ${y2 + 14},${x2} ${y2 + 14}`} className={`d-edge ${lit ? "active" : ""}`} style={{ strokeWidth: lit ? 1.5 : 1 }} />;
          }))}
          {OBJS.map((o) => {
            const [x, y] = POS.get(o.id)!;
            const got = done.has(o.id);
            const kn = known.has(o.id);
            return (
              <g key={o.id} opacity={kn ? 1 : 0.35}>
                <rect x={x} y={y} width={36} height={28} rx={4} style={{ fill: got ? kindFill[o.kind] : "var(--paper)", stroke: kindFill[o.kind], strokeWidth: 1.5, strokeDasharray: kn && !got ? "3 2" : undefined }} />
                <text x={x + 18} y={y + 18} textAnchor="middle" style={{ fontSize: 10.5, fontFamily: "var(--font-mono)", fill: got ? "var(--paper)" : "var(--ink)" }}>
                  {kn ? o.id : "?"}
                </text>
              </g>
            );
          })}
          <g style={{ fontSize: 10.5, fontFamily: "var(--font-sans)", fill: "var(--ink-3)" }}>
            <text x={8} y={332}>commit</text>
            <rect x={48} y={324} width={8} height={8} style={{ fill: kindFill.commit }} />
            <text x={70} y={332}>tree</text>
            <rect x={94} y={324} width={8} height={8} style={{ fill: kindFill.tree }} />
            <text x={116} y={332}>blob</text>
            <rect x={142} y={324} width={8} height={8} style={{ fill: "var(--ok)" }} />
            <text x={166} y={332}>? = not yet discovered, dashed = known but not fetched</text>
          </g>
        </svg>
        <div style={{ borderLeft: "1px solid var(--rule)", padding: "0.8rem", fontFamily: "var(--font-sans)", fontSize: "0.8rem", minWidth: 0 }}>
          <div style={{ fontWeight: 600, marginBottom: "0.4rem" }}>{mode === "kv" ? "Key/value store requests" : "Pack transfer"}</div>
          {mode === "pack" ? (
            <p style={{ margin: 0, color: "var(--ink-2)" }}>One request returns one stream with every reachable object, so the client never has to discover ids one hop at a time.</p>
          ) : (
            <ol className="mono" style={{ margin: 0, padding: 0, listStyle: "none", fontSize: "0.72rem", color: "var(--ink-2)", minHeight: "7rem" }}>
              {log.length === 0 && <li>no requests yet</li>}
              {log.map((id) => (
                <li key={id}>GET {id} {"->"} {byId.get(id)!.kind}{byId.get(id)!.kids.length ? ` [${byId.get(id)!.kids.join(", ")}]` : ""}</li>
              ))}
            </ol>
          )}
          <div className="grid-auto" style={{ marginTop: "0.8rem", gridTemplateColumns: "repeat(3, minmax(0, 1fr))", gap: "0.5rem" }}>
            <div className="stat"><div className="v" style={{ fontSize: "1.2rem" }}>{fetched}/{OBJS.length}</div><div className="k">objects</div></div>
            <div className="stat"><div className="v" style={{ fontSize: "1.2rem" }}>{roundTrips}</div><div className="k">round trips</div></div>
            <div className="stat"><div className="v" style={{ fontSize: "1.2rem" }}>{mode === "pack" ? 1 : lvFetched}</div><div className="k">min. with batching</div></div>
          </div>
        </div>
      </div>
      <div className="caption-box" aria-live="polite">
        <p>
          {mode === "kv"
            ? "A commit names its parent and tree only by id. The client cannot know the next id before it has read the previous object, so a one-key-per-object store costs one round trip per hop. Even if requests at the same depth are batched, the number of round trips is at least the depth of the graph walked so far (rightmost counter). The graph and ids here are illustrative."
            : "A packfile transfer sends the whole closure in one stream. This is why the Git wire protocol is built on packfiles, and why a store of loose objects is a poor fit for clone and fetch."}
        </p>
        <div className="ref">research-notes.md: 9.1 figure 1 (our own illustration of the idea)</div>
      </div>
    </div>
  );
}

// ------------------------------------------------------------------ pack layout
const PACK_ORDER = ["c3", "c2", "c1", "t3", "t2", "t1", "s3", "s2", "s1", "main3", "main2", "main1", "readme", "util"];

export function PackLayout() {
  const walk = useMemo(() => {
    // depth-first walk order a checkout of c3 and its history would follow
    const seen = new Set<string>();
    const out: string[] = [];
    const visit = (id: string) => {
      if (seen.has(id)) return;
      seen.add(id);
      out.push(id);
      byId.get(id)!.kids.forEach(visit);
    };
    visit("c3");
    return out;
  }, []);
  const offsets = new Map<string, number>();
  let off = 12;
  const total = PACK_ORDER.reduce((a, id) => a + byId.get(id)!.size, 0);
  for (const id of PACK_ORDER) (offsets.set(id, off), (off += byId.get(id)!.size));
  const W = 880;
  const scale = (W - 20) / total;
  const [hover, setHover] = useState<string | null>(null);
  const seq = walk.map((id) => offsets.get(id)!);
  return (
    <div className="diagram">
      <div className="stage" style={{ padding: "0.5rem 0.5rem 0.2rem" }}>
        <svg viewBox="0 0 900 270" role="img" aria-label="A pack file laid out by object type, with the order a graph walk visits each object">
          <text x={10} y={16} style={{ fontSize: 11, fontFamily: "var(--font-sans)", fill: "var(--ink-3)" }}>
            pack file, left to right by byte offset (segments sized by object size; illustrative)
          </text>
          {PACK_ORDER.map((id) => {
            const o = byId.get(id)!;
            const x = 10 + (offsets.get(id)! - 12) * scale;
            const w = Math.max(o.size * scale - 2, 8);
            return (
              <g key={id} onMouseEnter={() => setHover(id)} onMouseLeave={() => setHover(null)}>
                <rect x={x} y={26} width={w} height={34} rx={2} style={{ fill: kindFill[o.kind], opacity: hover && hover !== id ? 0.35 : 0.9 }} />
                <text x={x + w / 2} y={47} textAnchor="middle" style={{ fontSize: 10, fontFamily: "var(--font-mono)", fill: "var(--paper)" }}>
                  {w > 22 ? id : ""}
                </text>
              </g>
            );
          })}
          <text x={10} y={84} style={{ fontSize: 11, fontFamily: "var(--font-sans)", fill: "var(--ink-3)" }}>
            each dot is one read during a depth-first walk from the newest commit; time runs downward
          </text>
          {walk.map((id, k) => {
            const cx = 10 + (offsets.get(id)! - 12) * scale + (byId.get(id)!.size * scale) / 2;
            const cy = 100 + k * 11.5;
            const prev = k > 0 ? walk[k - 1] : null;
            const px = prev ? 10 + (offsets.get(prev)! - 12) * scale + (byId.get(prev)!.size * scale) / 2 : cx;
            return (
              <g key={id}>
                {prev && <line x1={px} y1={cy - 11.5} x2={cx} y2={cy} style={{ stroke: "var(--accent)", strokeWidth: 1.25, opacity: 0.7 }} />}
                <circle r={3.2} cx={cx} cy={cy} style={{ fill: kindFill[byId.get(id)!.kind] }} />
                <text x={cx + 7} y={cy + 3} style={{ fontSize: 9, fontFamily: "var(--font-mono)", fill: "var(--ink-3)" }}>{k + 1} {id}</text>
              </g>
            );
          })}
        </svg>
      </div>
      <div className="caption-box">
        <p>
          A pack groups objects by type and stores many as deltas against others, so its layout is tuned for size, not for graph traversal. Following the
          DAG means reading offsets {seq.slice(0, 7).join(", ")} and on, which is the opposite of sequential I/O. On local NVMe this is tolerable; spread
          across a network filesystem it becomes many small random reads. This is why Halyard keeps a real bare repository on local disk for every Git
          operation and uses the object store only for immutable packs and the log.
        </p>
        <div className="ref">research-notes.md: 9.1 figure 2 (our own illustration; offsets are not from a real pack)</div>
      </div>
    </div>
  );
}
