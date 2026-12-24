"use client";

import { useEffect, useState } from "react";
import { usePoll } from "@/lib/usePoll";
import { flattenNode, type NodeInfo, type Overview } from "@/lib/types";
import { nsToHuman } from "@/lib/format";
import { backendGate } from "./BackendState";

interface LogRow {
  t: string;
  what: string;
  status: string;
  body: string;
  bad: boolean;
}

/** Turn a node's JSON reply into one readable line; fall back to the raw text. */
function describe(status: number, text: string): string {
  let j: Record<string, unknown> | null = null;
  try { j = JSON.parse(text); } catch {}
  if (status === 401 || status === 403) return "admin token missing or rejected; set HALYARD_ADMIN_TOKEN for this site";
  if (j && typeof j.entries === "number" && typeof j.millis === "number") return `replayed ${j.entries} log entr${j.entries === 1 ? "y" : "ies"} in ${j.millis} ms`;
  if (j && j.ok === true) return "ok";
  if (j && typeof j.error === "string") return j.error;
  return text.trim().slice(0, 300);
}

export function FailureSim() {
  const ov = usePoll<Overview>("/api/overview", 1000);
  const nd = usePoll<NodeInfo[]>("/api/nodes", 1000);
  const [log, setLog] = useState<LogRow[]>([]);
  const [busy, setBusy] = useState<string | null>(null);
  const [armed, setArmed] = useState<string | null>(null);
  const [drop, setDrop] = useState(0.5);
  const [delay, setDelay] = useState(100);
  const [rbNode, setRbNode] = useState("");
  const [rbRepo, setRbRepo] = useState("");

  // A pending wipe confirmation expires, so a stray click minutes later cannot destroy a disk.
  useEffect(() => {
    if (!armed) return;
    const t = window.setTimeout(() => setArmed(null), 6000);
    const esc = (e: KeyboardEvent) => { if (e.key === "Escape") setArmed(null); };
    window.addEventListener("keydown", esc);
    return () => { window.clearTimeout(t); window.removeEventListener("keydown", esc); };
  }, [armed]);

  async function act(label: string, url: string, init?: RequestInit) {
    setBusy(label);
    let row: LogRow;
    try {
      const res = await fetch(url, { method: "POST", ...init });
      const text = await res.text();
      row = { t: new Date().toLocaleTimeString(), what: label, status: `HTTP ${res.status}`, body: describe(res.status, text), bad: !res.ok };
    } catch (e) {
      row = { t: new Date().toLocaleTimeString(), what: label, status: "network error", body: e instanceof Error ? e.message : String(e), bad: true };
    }
    setLog((l) => [row, ...l].slice(0, 25));
    setBusy(null);
    setArmed(null);
    ov.refresh();
    nd.refresh();
  }

  const gate = backendGate(ov);
  if (gate || !ov.data) return gate;
  const nodes = (ov.data.nodes ?? []).map(flattenNode);
  const repos = ov.data.repos ?? [];
  const reg = new Map((nd.data ?? []).map((n) => [n.name, n]));
  // One row per repository and node. The coordinator lists only nodes that hold a copy, so a wiped node would
  // otherwise vanish from the table; show it explicitly as having no local copy.
  const matrix = repos.flatMap((r) => nodes.map((n) => {
    const p = (r.replicas ?? []).find((x) => x.node === n.name && x.held !== false);
    return { repo: r.repo, last: r.last_seq, node: n.name, applied: p ? p.applied_seq : null, lag: p ? p.lag_seq : null };
  }));
  matrix.sort((a, b) => Number(a.applied === null) - Number(b.applied === null));
  const lagging = matrix.filter((m) => m.lag !== null && m.lag > 0);
  const missing = matrix.filter((m) => m.applied === null).length;
  const rbN = rbNode || nodes[0]?.name || "";
  const rbR = rbRepo || repos[0]?.repo || "";

  return (
    <div style={{ display: "grid", gap: "1.5rem", gridTemplateColumns: "minmax(0, 1fr)" }}>
      <div className="offline" style={{ background: "var(--warn-soft)", borderColor: "color-mix(in srgb, var(--warn) 45%, var(--rule))" }}>
        <h2 style={{ color: "var(--warn)" }}>Acts on the local demo stack</h2>
        Buttons here call the fault API of the coordinator that this site is configured to use. They really stop nodes, delete their local repositories and drop gossip packets. The object store is not touched, which is the point:
        everything should recover from it. The fault API is for test environments only: with the demo tokens it is as open as the example values in <span className="mono">docker-compose.yml</span>. This site sends HALYARD_ADMIN_TOKEN from the server when it is set.
      </div>

      <section className="panel" aria-labelledby="fn-h">
        <header><span id="fn-h">Nodes</span><span style={{ fontWeight: 400, color: "var(--ink-3)" }}>state refreshes every second</span></header>
        <div className="scroll-x">
          <table className="dtable">
            <thead><tr><th>node</th><th>state</th><th>repos applied</th><th>gossip faults</th><th>actions</th></tr></thead>
            <tbody>
              {nodes.length === 0 && <tr><td colSpan={5} style={{ color: "var(--ink-3)" }}>No nodes registered.</td></tr>}
              {nodes.map((n) => {
                const r = reg.get(n.name);
                const down = n.disabled || n.reachable === false;
                return (
                  <tr key={n.name}>
                    <td className="mono">{n.name}</td>
                    <td><span className={`pill ${n.disabled ? "fault" : n.reachable === false ? "fault" : (n.healthy ?? r?.healthy) === false ? "warn" : "ok"}`}><span className="dot" />{n.disabled ? "killed" : n.reachable === false ? "unreachable" : (n.healthy ?? r?.healthy) === false ? "unhealthy" : "healthy"}</span></td>
                    <td className="mono">{(n.repos ?? []).map((x) => `${x.repo}@${x.applied_seq}`).join(", ") || "none"}</td>
                    <td className="mono">{n.gossip ? `drop ${Math.round((n.gossip.drop_rate ?? 0) * 100)}%, delay ${n.gossip.delay_ms ?? 0} ms` : "n/a"}</td>
                    <td>
                      <div style={{ display: "flex", gap: "0.4rem", flexWrap: "wrap" }}>
                        <button className="btn danger" disabled={!!busy || n.disabled} aria-label={`Kill ${n.name}`} onClick={() => act(`kill ${n.name}`, `/api/fault/${n.name}/kill`)}>Kill</button>
                        <button className="btn" disabled={!!busy || (!n.disabled && !down)} aria-label={`Restart ${n.name}`} onClick={() => act(`restart ${n.name}`, `/api/fault/${n.name}/restart`)}>Restart</button>
                        {armed === `wipe-${n.name}` ? (
                          <>
                            <button className="btn danger" disabled={!!busy} onClick={() => act(`wipe ${n.name}`, `/api/fault/${n.name}/wipe`)}>Confirm wipe {n.name}</button>
                            <button className="btn" onClick={() => setArmed(null)}>Cancel</button>
                          </>
                        ) : (
                          <button className="btn danger" disabled={!!busy} aria-label={`Wipe disk of ${n.name}`} onClick={() => setArmed(`wipe-${n.name}`)}>Wipe disk</button>
                        )}
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </section>

      <div style={{ display: "grid", gap: "1rem", gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 22rem), 1fr))" }}>
        <section className="panel" aria-labelledby="fg-h">
          <header><span id="fg-h">Gossip faults</span></header>
          <div className="body" style={{ display: "grid", gap: "0.9rem" }}>
            <label className="field"><span>Drop probability: <b className="num">{Math.round(drop * 100)}%</b></span><input type="range" min={0} max={1} step={0.05} value={drop} onChange={(e) => setDrop(+e.target.value)} /></label>
            <label className="field"><span>Added delay: <b className="num">{delay} ms</b></span><input type="range" min={0} max={2000} step={50} value={delay} onChange={(e) => setDelay(+e.target.value)} /></label>
            <div style={{ display: "flex", gap: "0.4rem", flexWrap: "wrap" }}>
              <button className="btn primary" disabled={!!busy || !nodes.length} onClick={async () => { for (const n of nodes) await act(`gossip ${n.name} drop=${drop} delay=${delay}ms`, `/api/fault/${n.name}/gossip?drop=${drop}&delay_ms=${delay}`); }}>Apply to all nodes</button>
              <button className="btn" disabled={!!busy || !nodes.length} onClick={async () => { for (const n of nodes) await act(`gossip ${n.name} cleared`, `/api/fault/${n.name}/gossip?drop=0&delay_ms=0`); }}>Clear</button>
            </div>
            <p style={{ margin: 0, fontFamily: "var(--font-sans)", fontSize: "0.78rem", color: "var(--ink-3)" }}>Expected result: replicas still converge, only later, because the anti-entropy poll and the freshness check on reads do not depend on gossip.</p>
          </div>
        </section>
        <section className="panel" aria-labelledby="fr-h">
          <header><span id="fr-h">Rebuild a repository from the object store</span></header>
          <div className="body" style={{ display: "grid", gap: "0.9rem" }}>
            <label className="field">Node<select value={rbN} onChange={(e) => setRbNode(e.target.value)}>{nodes.map((n) => <option key={n.name}>{n.name}</option>)}</select></label>
            <label className="field">Repository
              {repos.length ? <select value={rbR} onChange={(e) => setRbRepo(e.target.value)}>{repos.map((r) => <option key={r.repo}>{r.repo}</option>)}</select> : <input value={rbRepo} placeholder="org/repo" onChange={(e) => setRbRepo(e.target.value)} />}
            </label>
            <div><button className="btn primary" disabled={!!busy || !rbN || !rbR} onClick={() => act(`rebuild ${rbR} on ${rbN}`, "/api/rebuild", { headers: { "content-type": "application/json" }, body: JSON.stringify({ node: rbN, repo: rbR }) })}>Rebuild</button></div>
            <p style={{ margin: 0, fontFamily: "var(--font-sans)", fontSize: "0.78rem", color: "var(--ink-3)" }}>Deletes the node&apos;s local copy and replays the log. The response reports entries replayed and milliseconds taken.</p>
          </div>
        </section>
      </div>

      <section className="panel" aria-labelledby="fs-h">
        <header>
          <span id="fs-h">System response</span>
          <span className={`pill ${lagging.length ? "warn" : "ok"}`}><span className="dot" />{lagging.length ? `${lagging.length} replica${lagging.length === 1 ? "" : "s"} behind` : "every existing copy is caught up"}</span>
        </header>
        {missing > 0 && <p style={{ margin: 0, padding: "0.6rem 1rem 0", fontFamily: "var(--font-sans)", fontSize: "0.78rem", color: "var(--ink-3)" }}>{missing} node and repository pair{missing === 1 ? " has" : "s have"} no local copy. That is normal after a wipe or for a repository a node was never asked to serve; the copy is rebuilt from the object store when needed.</p>}
        <div className="scroll-x">
          <table className="dtable">
            <thead><tr><th>repository</th><th>node</th><th className="n">applied seq</th><th className="n">last seq</th><th className="n">lag (entries)</th><th className="n" title="Largest apply lag this node has seen since it started">worst lag seen</th></tr></thead>
            <tbody>
              {repos.length === 0 && <tr><td colSpan={6} style={{ color: "var(--ink-3)" }}>No repositories yet. Push one through the gateway (port 8000) and it appears here.</td></tr>}
              {matrix.map((m) => (
                <tr key={m.repo + m.node} style={m.applied === null ? { opacity: 0.7 } : undefined}>
                  <td className="mono">{m.repo}</td><td className="mono">{m.node}</td>
                  <td className="n">{m.applied === null ? <span style={{ color: "var(--ink-3)" }}>no local copy</span> : m.applied}</td>
                  <td className="n">{m.last}</td>
                  <td className="n" style={{ color: m.lag ? "var(--warn)" : undefined }}>{m.lag === null ? "n/a" : m.lag}</td>
                  <td className="n">{nsToHuman(nodes.find((n) => n.name === m.node)?.stats?.lag_max_ns)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>

      <section className="panel" aria-labelledby="fl-h">
        <header><span id="fl-h">Action log</span>{busy && <span className="pill">running {busy}</span>}</header>
        <div className="body">
          {log.length === 0 ? <p style={{ margin: 0, color: "var(--ink-3)", fontFamily: "var(--font-sans)", fontSize: "0.85rem" }}>No actions yet in this browser session.</p> : (
            <ol className="mono" style={{ margin: 0, padding: 0, listStyle: "none", display: "grid", gap: "0.4rem", fontSize: "0.75rem" }}>
              {log.map((l, i) => (
                <li key={i} style={{ overflowWrap: "anywhere" }}><span style={{ color: "var(--ink-3)" }}>{l.t}</span> {l.what} <span className={`pill ${l.bad ? "fault" : "ok"}`}>{l.status}</span> <span style={{ color: "var(--ink-2)" }}>{l.body}</span></li>
              ))}
            </ol>
          )}
        </div>
      </section>
    </div>
  );
}
