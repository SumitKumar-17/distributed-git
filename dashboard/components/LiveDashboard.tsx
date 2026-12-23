"use client";

import Link from "next/link";
import { useEffect, useState } from "react";
import { usePoll } from "@/lib/usePoll";
import { flattenNode, type NodeInfo, type Overview } from "@/lib/types";
import { ago, bytes, fmtInt, nsToHuman } from "@/lib/format";
import { BackendOffline } from "./BackendOffline";

function Stat({ v, k, tone }: { v: string; k: string; tone?: "ok" | "warn" | "fault" }) {
  return (
    <div className="panel" style={{ padding: "0.9rem 1rem" }}>
      <div className="stat">
        <div className="v" style={tone ? { color: `var(--${tone})` } : undefined}>{v}</div>
        <div className="k">{k}</div>
      </div>
    </div>
  );
}

function flat(o: unknown): string {
  if (o === null || typeof o !== "object") return String(o);
  return Object.entries(o as Record<string, unknown>).map(([k, v]) => `${k}=${typeof v === "object" ? JSON.stringify(v) : String(v)}`).join("  ");
}

export function LiveDashboard() {
  const [paused, setPaused] = useState(false);
  const ov = usePoll<Overview>("/api/overview", 2000, !paused);
  const nd = usePoll<NodeInfo[]>("/api/nodes", 2000, !paused);
  const gw = usePoll<unknown>("/api/gateway", 4000, !paused);
  const [, force] = useState(0);
  useEffect(() => {
    const t = setInterval(() => force((x) => x + 1), 1000);
    return () => clearInterval(t);
  }, []);

  if (ov.status === "loading") return <div className="empty">Connecting to the coordinator...</div>;
  if (ov.status === "offline") return <BackendOffline target={ov.target} error={ov.error} />;
  if (ov.status === "error" || !ov.data) {
    return (
      <div className="offline" role="alert">
        <h2>Coordinator returned an error</h2>
        <div>{ov.error ?? "Unexpected response"}. The coordinator is reachable but did not return an overview; check its logs.</div>
      </div>
    );
  }
  const o = ov.data;
  const nodes = (o.nodes ?? []).map(flattenNode);
  const repos = o.repos ?? [];
  const reg = new Map((nd.data ?? []).map((n) => [n.name, n]));
  const lastSeen = (name: string, own?: string) => own ?? reg.get(name)?.last_seen;
  const healthy = nodes.filter((n) => n.reachable !== false && !n.disabled && (n.healthy ?? reg.get(n.name)?.healthy ?? true)).length;
  const sumSeq = repos.reduce((a, r) => a + r.last_seq, 0);
  const ptrs = repos.reduce((a, r) => a + (r.entries ?? 0), 0);
  const lags = repos.flatMap((r) => r.replicas ?? []);
  const maxLag = lags.reduce((a, r) => Math.max(a, r.lag_seq), 0);
  const maxLagNs = nodes.reduce((a, n) => Math.max(a, n.stats?.lag_max_ns ?? 0), 0);
  const comp = nodes.reduce((a, n) => a + (n.stats?.compactions ?? 0), 0);
  const compErr = nodes.reduce((a, n) => a + (n.stats?.compaction_errors ?? 0), 0);
  const stale = ov.updatedAt ? Math.round((Date.now() - ov.updatedAt) / 1000) : null;

  return (
    <div style={{ display: "grid", gap: "1.5rem", gridTemplateColumns: "minmax(0, 1fr)" }}>
      <div style={{ display: "flex", flexWrap: "wrap", gap: "0.75rem", alignItems: "center", fontFamily: "var(--font-sans)", fontSize: "0.8rem", color: "var(--ink-3)" }}>
        <span className={`pill ${paused ? "warn" : "ok"}`}><span className="dot" />{paused ? "paused" : "live"}</span>
        <span>updated {stale === null ? "never" : `${stale}s ago`}</span>
        <button className="btn" onClick={() => setPaused(!paused)}>{paused ? "Resume" : "Pause"}</button>
      </div>

      <div className="grid-auto">
        <Stat v={`${healthy}/${nodes.length}`} k="nodes healthy" tone={nodes.length && healthy < nodes.length ? "warn" : "ok"} />
        <Stat v={String(repos.length)} k="repositories" />
        <Stat v={fmtInt(sumSeq)} k="WAL sequence, summed over repos" />
        <Stat v={fmtInt(ptrs)} k="index pointers after compaction" />
        <Stat v={maxLag === 0 ? "0" : String(maxLag)} k="max replica lag (entries)" tone={maxLag > 0 ? "warn" : "ok"} />
        <Stat v={maxLagNs ? nsToHuman(maxLagNs) : "n/a"} k="max replication lag observed (time)" />
        <Stat v={o.store?.objects !== undefined ? fmtInt(o.store.objects) : "n/a"} k="objects in the store" />
        <Stat v={bytes(o.store?.bytes)} k="bytes in the store" />
      </div>

      <section className="panel" aria-labelledby="nodes-h">
        <header><span id="nodes-h">Nodes</span><span style={{ fontWeight: 400, color: "var(--ink-3)" }}>from /api/overview and /api/nodes</span></header>
        <div className="scroll-x">
          <table className="dtable">
            <thead><tr><th>node</th><th>state</th><th>last heartbeat</th><th className="n">repos</th><th className="n">pushes</th><th className="n">conflicts</th><th className="n">fetches</th><th className="n">rebuilds</th><th className="n">lag avg</th><th className="n">lag max</th><th className="n">gossip rx</th><th className="n">dropped</th></tr></thead>
            <tbody>
              {nodes.length === 0 && <tr><td colSpan={12} style={{ color: "var(--ink-3)" }}>The coordinator reports no nodes.</td></tr>}
              {nodes.map((n) => {
                const r = reg.get(n.name);
                const state = n.disabled ? ["fault", "killed"] : n.reachable === false ? ["fault", "unreachable"] : (n.healthy ?? r?.healthy) === false ? ["warn", "unhealthy"] : ["ok", "healthy"];
                return (
                  <tr key={n.name}>
                    <td className="mono">{n.name}</td>
                    <td><span className={`pill ${state[0]}`}><span className="dot" />{state[1]}</span></td>
                    <td>{ago(lastSeen(n.name, n.last_seen))}</td>
                    <td className="n">{n.repos?.length ?? "n/a"}</td>
                    <td className="n">{n.stats?.pushes ?? "n/a"}</td>
                    <td className="n">{n.stats?.push_conflicts ?? "n/a"}</td>
                    <td className="n">{n.stats?.fetches ?? "n/a"}</td>
                    <td className="n">{n.stats?.rebuilds ?? "n/a"}</td>
                    <td className="n">{nsToHuman(n.stats?.lag_avg_ns)}</td>
                    <td className="n">{nsToHuman(n.stats?.lag_max_ns)}</td>
                    <td className="n">{n.gossip?.received ?? "n/a"}</td>
                    <td className="n">{n.gossip?.dropped ?? "n/a"}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </section>

      <section className="panel" aria-labelledby="repos-h">
        <header><span id="repos-h">Repositories, replicas and compaction</span><span style={{ fontWeight: 400, color: "var(--ink-3)" }}>frontier = highest seq covered by a compaction pointer</span></header>
        <div className="scroll-x">
          <table className="dtable">
            <thead><tr><th>repository</th><th className="n">last seq</th><th className="n">frontier</th><th className="n">pointers</th><th className="n">refs</th><th>replicas (applied seq)</th><th></th></tr></thead>
            <tbody>
              {repos.length === 0 && <tr><td colSpan={7} style={{ color: "var(--ink-3)" }}>No repositories yet. Push one through the gateway, or call POST /api/repos/{"{repo}"}/seed on the coordinator.</td></tr>}
              {repos.map((r) => (
                <tr key={r.repo}>
                  <td className="mono">{r.repo}</td>
                  <td className="n">{r.last_seq}</td>
                  <td className="n">{r.frontier_seq ?? "n/a"}</td>
                  <td className="n">{r.entries ?? "n/a"}</td>
                  <td className="n">{r.refs ?? "n/a"}</td>
                  <td>
                    <div style={{ display: "flex", gap: "0.35rem", flexWrap: "wrap" }}>
                      {(r.replicas ?? []).map((p) => (
                        <span key={p.node} className={`pill ${p.lag_seq === 0 ? "ok" : p.lag_seq < 3 ? "warn" : "fault"}`} title={`lag ${p.lag_seq} entries`}>
                          {p.node}: {p.applied_seq}{p.lag_seq ? ` (-${p.lag_seq})` : ""}
                        </span>
                      ))}
                      {(r.replicas ?? []).length === 0 && <span style={{ color: "var(--ink-3)" }}>none reported</span>}
                    </div>
                  </td>
                  <td><Link href={`/wal?repo=${encodeURIComponent(r.repo)}`}>WAL</Link></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>

      <div style={{ display: "grid", gap: "1rem", gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 22rem), 1fr))" }}>
        <section className="panel" aria-labelledby="comp-h">
          <header><span id="comp-h">Compaction</span></header>
          <div className="body" style={{ fontFamily: "var(--font-sans)", fontSize: "0.85rem" }}>
            <p style={{ margin: 0 }}>
              {comp} compaction{comp === 1 ? "" : "s"} completed across nodes, {compErr} error{compErr === 1 ? "" : "s"}.
              {" "}Time spent compacting: {nsToHuman(nodes.reduce((a, n) => a + (n.stats?.compact_ns ?? 0), 0))}.
            </p>
            <p style={{ margin: "0.5rem 0 0", color: "var(--ink-3)" }}>
              Per repository, the gap between last seq and frontier is the part of the log not yet folded into larger packs. Open a repository in the WAL explorer to see the pointers.
            </p>
          </div>
        </section>
        <section className="panel" aria-labelledby="ops-h">
          <header><span id="ops-h">Recent operations</span><span style={{ fontWeight: 400, color: "var(--ink-3)" }}>gateway routing log</span></header>
          <div className="body" style={{ fontSize: "0.78rem" }}>
            {gw.status === "online" ? (
              <GatewayLog data={gw.data} />
            ) : (
              <p style={{ margin: 0, color: "var(--ink-3)", fontFamily: "var(--font-sans)" }}>
                Gateway not reachable ({gw.error ?? "no response"}), so recent routing decisions are not available. Node counters above are still live.
              </p>
            )}
          </div>
        </section>
      </div>
    </div>
  );
}

function GatewayLog({ data }: { data: unknown }) {
  let list: unknown[] = [];
  if (Array.isArray(data)) list = data;
  else if (data && typeof data === "object") {
    const d = data as Record<string, unknown>;
    const k = Object.keys(d).find((x) => Array.isArray(d[x]));
    if (k) list = d[k] as unknown[];
    else list = [d];
  }
  if (!list.length) return <p style={{ margin: 0, color: "var(--ink-3)", fontFamily: "var(--font-sans)" }}>The gateway has not routed any request yet.</p>;
  return (
    <ol className="mono" style={{ margin: 0, padding: 0, listStyle: "none", display: "grid", gap: "0.25rem", maxHeight: "16rem", overflow: "auto" }}>
      {list.slice(-30).reverse().map((e, i) => (
        <li key={i} style={{ overflowWrap: "anywhere" }}>{flat(e)}</li>
      ))}
    </ol>
  );
}
