"use client";

import { useSearchParams } from "next/navigation";
import { useMemo, useState } from "react";
import { usePoll } from "@/lib/usePoll";
import { flattenNode, type IndexEntry, type Overview, type RepoIndex } from "@/lib/types";
import { bytes, fmtNum } from "@/lib/format";
import { BackendOffline } from "./BackendOffline";

const sizeOf = (e: IndexEntry) => e.size ?? e.pack?.size;

function Staircase({ idx, replicas, sel, onSel }: { idx: RepoIndex; replicas: { node: string; applied_seq: number; lag_seq: number }[]; sel: number | null; onSel: (seq: number | null) => void }) {
  const entries = [...(idx.entries ?? [])].sort((a, b) => a.seq - b.seq);
  const W = 960;
  const L = 56;
  const R = 24;
  const T = 30;
  const plotH = 190;
  const H = T + plotH + 90;
  const last = Math.max(idx.last_seq, 1);
  const X = (s: number) => L + (s / last) * (W - L - R);
  const sizes = entries.map((e) => sizeOf(e) ?? 0).filter((s) => s > 0);
  const maxS = Math.max(...sizes, 1);
  const minS = Math.min(...sizes, maxS);
  const hFor = (s: number | undefined) => {
    if (!s || s <= 0) return 14;
    if (maxS === minS) return plotH * 0.6;
    return 14 + ((Math.log(s) - Math.log(minS)) / (Math.log(maxS) - Math.log(minS))) * (plotH - 28);
  };
  const frontier = idx.frontier ?? 0;
  const lanes = new Map<string, number>();
  return (
    <svg viewBox={`0 0 ${W} ${H}`} role="img" aria-label={`Index pointers covering sequence 1 to ${idx.last_seq}, frontier at ${frontier}`} style={{ width: "100%", height: "auto", fontFamily: "var(--font-sans)" }}>
      <text x={L} y={16} style={{ fontSize: 11, fill: "var(--ink-3)" }}>pointer width = sequence range covered, pointer height = pack size (log scale)</text>
      {entries.map((e) => {
        const from = e.from ?? e.seq;
        const x0 = X(from - 1);
        const x1 = X(e.seq);
        const h = hFor(sizeOf(e));
        const comp = e.kind === "compaction" || from < e.seq;
        const on = sel === e.seq;
        return (
          <g key={e.seq} onClick={() => onSel(on ? null : e.seq)} style={{ cursor: "pointer" }} tabIndex={0} role="button" aria-label={`Pointer ${from === e.seq ? e.seq : `${from} to ${e.seq}`}`} onKeyDown={(k) => (k.key === "Enter" || k.key === " ") && onSel(on ? null : e.seq)}>
            <rect x={x0 + 0.5} y={T + plotH - h} width={Math.max(x1 - x0 - 1, 1.5)} height={h} rx={2} style={{ fill: comp ? "var(--accent)" : "var(--warn)", opacity: sel === null || on ? 0.9 : 0.4, stroke: on ? "var(--ink)" : "none", strokeWidth: 2 }} />
            {x1 - x0 > 46 && <text x={(x0 + x1) / 2} y={T + plotH - h - 5} textAnchor="middle" style={{ fontSize: 9.5, fontFamily: "var(--font-mono)", fill: "var(--ink-2)" }}>{from === e.seq ? `#${e.seq}` : `${from}..${e.seq}`}</text>}
          </g>
        );
      })}
      <line x1={L} x2={W - R} y1={T + plotH} y2={T + plotH} style={{ stroke: "var(--ink-3)" }} />
      {[0, 0.25, 0.5, 0.75, 1].map((t) => (
        <g key={t}>
          <line x1={X(t * last)} x2={X(t * last)} y1={T + plotH} y2={T + plotH + 4} style={{ stroke: "var(--ink-3)" }} />
          <text x={X(t * last)} y={T + plotH + 16} textAnchor="middle" style={{ fontSize: 10, fontFamily: "var(--font-mono)", fill: "var(--ink-3)" }}>{Math.round(t * last)}</text>
        </g>
      ))}
      {frontier > 0 && (
        <g>
          <line x1={X(frontier)} x2={X(frontier)} y1={T - 8} y2={T + plotH} strokeDasharray="4 3" style={{ stroke: "var(--ink)", strokeWidth: 1.5 }} />
          <text x={X(frontier) + (X(frontier) > W - 140 ? -6 : 6)} textAnchor={X(frontier) > W - 140 ? "end" : "start"} y={T + 8} style={{ fontSize: 11, fontWeight: 600, fill: "var(--ink)" }}>frontier {frontier}</text>
        </g>
      )}
      <text x={W - R} y={T + plotH + 34} textAnchor="end" style={{ fontSize: 10.5, fill: "var(--ink-3)" }}>sequence number</text>
      {replicas.map((r) => {
        const lane = lanes.size;
        lanes.set(r.node, lane);
        const x = X(Math.min(r.applied_seq, last));
        const y = T + plotH + 44 + lane * 15;
        return (
          <g key={r.node}>
            <line x1={L} x2={x} y1={y} y2={y} style={{ stroke: r.lag_seq ? "var(--warn)" : "var(--ok)", strokeWidth: 3, opacity: 0.6 }} />
            <path d={`M${x} ${y - 6} l5 6 l-5 6 l-5 -6z`} style={{ fill: r.lag_seq ? "var(--warn)" : "var(--ok)" }} />
            <text x={L - 6} y={y + 4} textAnchor="end" style={{ fontSize: 10, fontFamily: "var(--font-mono)", fill: "var(--ink-2)" }}>{r.node}</text>
            <text x={x + 10} y={y + 4} style={{ fontSize: 10, fontFamily: "var(--font-mono)", fill: "var(--ink-2)" }}>applied {r.applied_seq}{r.lag_seq ? `, behind by ${r.lag_seq}` : ""}</text>
          </g>
        );
      })}
    </svg>
  );
}

export function WalExplorer() {
  const params = useSearchParams();
  const ov = usePoll<Overview>("/api/overview", 3000);
  const [repoSel, setRepo] = useState(params.get("repo") ?? "");
  const [nodeSel, setNode] = useState("");
  const [sel, setSel] = useState<number | null>(null);
  const repos = ov.data?.repos ?? [];
  const repo = repoSel || repos[0]?.repo || "";
  const nodes = (ov.data?.nodes ?? []).map(flattenNode);
  const url = repo ? `/api/index?repo=${encodeURIComponent(repo)}${nodeSel ? `&node=${encodeURIComponent(nodeSel)}` : ""}` : null;
  const ix = usePoll<RepoIndex>(url, 3000, ov.status === "online");
  const replicas = useMemo(() => repos.find((r) => r.repo === repo)?.replicas ?? [], [repos, repo]);

  if (ov.status === "loading") return <div className="empty">Connecting to the coordinator...</div>;
  if (ov.status === "offline") return <BackendOffline target={ov.target} error={ov.error} />;
  if (ov.status === "error") return <div className="offline"><h2>Coordinator returned an error</h2>{ov.error}</div>;

  const idx = ix.data;
  const entries = [...(idx?.entries ?? [])].sort((a, b) => a.seq - b.seq);
  const picked = entries.find((e) => e.seq === sel);
  const tiles = idx && entries.length ? entries[0].from ?? entries[0].seq : null;
  const gapless = idx ? entries.every((e, i) => (i === 0 ? (e.from ?? e.seq) === 1 : (e.from ?? e.seq) === entries[i - 1].seq + 1)) && (entries.length === 0 || entries[entries.length - 1].seq === idx.last_seq) : true;

  return (
    <div style={{ display: "grid", gap: "1.5rem", gridTemplateColumns: "minmax(0, 1fr)" }}>
      <div style={{ display: "flex", gap: "1rem", flexWrap: "wrap", alignItems: "end" }}>
        <label className="field" style={{ minWidth: "16rem" }}>Repository
          {repos.length ? (
            <select value={repo} onChange={(e) => { setRepo(e.target.value); setSel(null); }}>{repos.map((r) => <option key={r.repo}>{r.repo}</option>)}</select>
          ) : (
            <input value={repoSel} placeholder="org/repo" onChange={(e) => setRepo(e.target.value)} />
          )}
        </label>
        <label className="field">Read the index from
          <select value={nodeSel} onChange={(e) => setNode(e.target.value)}>
            <option value="">any healthy node</option>
            {nodes.map((n) => <option key={n.name}>{n.name}</option>)}
          </select>
        </label>
      </div>

      {!repo && <div className="empty">The coordinator knows no repositories yet. Push one through the gateway, then pick it here.</div>}
      {repo && ix.status === "loading" && <div className="empty">Reading the index...</div>}
      {repo && ix.status === "offline" && <BackendOffline what="node" error={ix.error} target={ix.target} />}
      {repo && ix.status === "error" && <div className="offline" role="alert"><h2>Could not read the index</h2>{ix.error}. The node must serve GET /admin/repos/{"{repo}"}/index (docs/admin-api.md).</div>}

      {idx && (
        <>
          <div className="grid-auto">
            <div className="panel" style={{ padding: "0.9rem 1rem" }}><div className="stat"><div className="v">{idx.last_seq}</div><div className="k">last_seq (published log length)</div></div></div>
            <div className="panel" style={{ padding: "0.9rem 1rem" }}><div className="stat"><div className="v">{idx.frontier ?? "n/a"}</div><div className="k">compaction frontier</div></div></div>
            <div className="panel" style={{ padding: "0.9rem 1rem" }}><div className="stat"><div className="v">{entries.length}</div><div className="k">pointers in the index</div></div></div>
            <div className="panel" style={{ padding: "0.9rem 1rem" }}><div className="stat"><div className="v">{Object.keys(idx.refs ?? {}).length}</div><div className="k">refs</div></div></div>
            <div className="panel" style={{ padding: "0.9rem 1rem" }}><div className="stat"><div className="v mono" style={{ fontSize: "1rem", overflowWrap: "anywhere" }}>{idx.etag ?? "n/a"}</div><div className="k">index ETag</div></div></div>
          </div>

          <section className="panel" aria-labelledby="stair-h">
            <header><span id="stair-h">Log staircase</span><span style={{ fontWeight: 400, color: "var(--ink-3)" }}>updated by {idx.updated_by ?? "n/a"}{idx.updated_at ? ` at ${idx.updated_at}` : ""}</span></header>
            <div className="body">
              <Staircase idx={idx} replicas={replicas} sel={sel} onSel={setSel} />
              <p style={{ fontFamily: "var(--font-sans)", fontSize: "0.78rem", color: "var(--ink-3)", margin: "0.5rem 0 0" }}>
                Blue pointers are compaction entries that cover a range, amber pointers are single pushes. Diamonds under the axis show how far each replica has applied the log.
                Pointers {gapless ? "tile the log from 1 to last_seq without gaps, as the protocol requires" : <b style={{ color: "var(--fault)" }}>do not tile [1, last_seq] without gaps; this violates protocol.md</b>}.
                {tiles && tiles !== 1 ? ` The first pointer starts at ${tiles}.` : ""}
              </p>
            </div>
          </section>

          {picked && (
            <section className="panel" aria-label="Selected pointer">
              <header>Pointer {picked.from && picked.from !== picked.seq ? `${picked.from}..${picked.seq}` : `#${picked.seq}`}<button className="btn" onClick={() => setSel(null)}>Close</button></header>
              <div className="body"><pre className="mono" style={{ margin: 0, fontSize: "0.75rem", overflowX: "auto" }}>{JSON.stringify(picked, null, 2)}</pre></div>
            </section>
          )}

          <section className="panel" aria-labelledby="ptr-h">
            <header><span id="ptr-h">Pointers</span><span style={{ fontWeight: 400, color: "var(--ink-3)" }}>every row is published: it is referenced by index.json</span></header>
            <div className="scroll-x">
              <table className="dtable">
                <thead><tr><th>covers</th><th>kind</th><th>id</th><th className="n">pack size</th><th>applied on</th><th>behind</th></tr></thead>
                <tbody>
                  {entries.length === 0 && <tr><td colSpan={6} style={{ color: "var(--ink-3)" }}>The index lists no pointers (an empty repository).</td></tr>}
                  {[...entries].reverse().map((e) => {
                    const done = replicas.filter((r) => r.applied_seq >= e.seq).map((r) => r.node);
                    const pend = replicas.filter((r) => r.applied_seq < e.seq).map((r) => r.node);
                    const from = e.from ?? e.seq;
                    return (
                      <tr key={e.seq} onClick={() => setSel(e.seq)} style={{ cursor: "pointer", background: sel === e.seq ? "var(--accent-soft)" : undefined }}>
                        <td className="mono">{from === e.seq ? `#${e.seq}` : `${from}..${e.seq}`}</td>
                        <td>{e.kind ?? (from < e.seq ? "compaction" : "push")}</td>
                        <td className="mono wrap" style={{ overflowWrap: "anywhere", maxWidth: "22rem" }}>{e.id ?? e.key ?? ""}</td>
                        <td className="n">{sizeOf(e) !== undefined ? bytes(sizeOf(e)) : "n/a"}</td>
                        <td>{done.length ? done.join(", ") : <span style={{ color: "var(--ink-3)" }}>{replicas.length ? "none" : "unknown"}</span>}</td>
                        <td>{pend.length ? <span className="pill warn">{pend.join(", ")}</span> : ""}</td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          </section>

          <div style={{ display: "grid", gap: "1rem", gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 24rem), 1fr))" }}>
            <section className="panel" aria-labelledby="refs-h">
              <header><span id="refs-h">Refs at last_seq {idx.last_seq}</span></header>
              <div className="scroll-x">
                <table className="dtable"><tbody>
                  {Object.entries(idx.refs ?? {}).map(([k, v]) => <tr key={k}><td className="mono">{k}</td><td className="mono">{String(v).slice(0, 12)}</td></tr>)}
                  {Object.keys(idx.refs ?? {}).length === 0 && <tr><td style={{ color: "var(--ink-3)" }}>no refs</td></tr>}
                </tbody></table>
              </div>
            </section>
            <section className="panel" aria-labelledby="pub-h">
              <header><span id="pub-h">Publication state</span></header>
              <div className="body" style={{ fontFamily: "var(--font-sans)", fontSize: "0.82rem", color: "var(--ink-2)" }}>
                <p style={{ margin: 0 }}>
                  A push is published when the index CAS succeeds, and only then does it get a sequence number. Packs and WAL entries uploaded before that are invisible here by design; a crash leaves them as garbage for the sweeper.
                </p>
                <p style={{ margin: "0.5rem 0 0" }}>
                  {fmtNum((idx.recent_ids ?? []).length)} recent ids are kept for deduplicating retried pushes after compaction.
                </p>
              </div>
            </section>
          </div>
        </>
      )}
    </div>
  );
}
