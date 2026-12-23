"use client";

import { useMemo, useState } from "react";
import type { BenchFile, RunRow, ScenarioRow, Summary } from "@/lib/benchmarks";
import { bytes, fmtNum, metricUnit } from "@/lib/format";
import { BarChart, LineChart, type BarItem, type Series } from "./Charts";

// Reference only. Approximate readings of the two charts in the public article, recorded in
// docs/research-notes.md section 9.2 (within about 1 percent of the axis range). These are NOT our results.
const REF_X = [3, 10, 25, 50, 75];
const REF = {
  clones_per_min: [
    { id: "ref-std", label: "Article: S3 Standard", y: [10800, 35000, 93000, 181000, 277000] },
    { id: "ref-exp", label: "Article: S3 Express", y: [11700, 39000, 92000, 183000, 295000] },
  ],
  pushes_per_min: [
    { id: "ref-std", label: "Article: S3 Standard", y: [5500, 5500, 5500, 5300, 5400] },
    { id: "ref-exp", label: "Article: S3 Express", y: [17500, 18100, 18400, 18100, 18000] },
  ],
} as const;

const str = (v: unknown) => (v === undefined || v === null || v === "" ? undefined : String(v));

function RunCard({ f }: { f: BenchFile }) {
  const m = f.meta as Record<string, unknown>;
  const c = f.config as Record<string, unknown>;
  const rows: [string, string | undefined][] = [
    ["CPU", [str(m.cpu_model), m.cpu_cores ? `${m.cpu_cores} cores` : undefined].filter(Boolean).join(", ") || undefined],
    ["Memory", typeof m.ram_total_mb === "number" ? bytes((m.ram_total_mb as number) * 1048576) : undefined],
    ["Disk", [str(m.disk_type), str(m.disk_model), str(m.workdir_filesystem)].filter(Boolean).join(", ") || undefined],
    ["OS", [str(m.os), str(m.arch), str(m.kernel)].filter(Boolean).join(" ") || undefined],
    ["Load average (start, end)", m.loadavg_1m_at_start !== undefined ? `${fmtNum(m.loadavg_1m_at_start as number, 2)}, ${fmtNum(m.loadavg_1m_at_end as number, 2)}` : undefined],
    ["Go, git", [str(m.go_version), str(m.git_version)].filter(Boolean).join(", ") || undefined],
    ["Commit", str(m.git_commit) ? `${String(m.git_commit).slice(0, 12)}${m.git_dirty ? " (working tree had local changes)" : ""}` : undefined],
    ["Profile", str(c.profile)],
    ["Repetitions", c.repetitions !== undefined ? `${c.repetitions} measured, ${c.warmup_repetitions ?? 0} warmup` : undefined],
    ["Cache policy", str(c.cache_policy)],
    ["Seed", str(c.seed)],
    ["Started", str(f.startedAt)],
  ];
  const missingHw = !str(m.cpu_model);
  return (
    <div className="panel">
      <header>
        <span>Run card</span>
        <span className="mono" style={{ fontWeight: 400, color: "var(--ink-3)" }}>{f.file}</span>
      </header>
      <div className="body">
        {missingHw && <p className="pill warn" style={{ marginBottom: "0.6rem" }}>Hardware was not recorded in this file</p>}
        {m.git_dirty === true && <p className="pill warn" style={{ margin: "0 0 0.6rem 0.4rem" }}>Built from a dirty working tree</p>}
        <dl style={{ display: "grid", gridTemplateColumns: "max-content 1fr", gap: "0.3rem 1rem", margin: 0, fontFamily: "var(--font-sans)", fontSize: "0.8rem" }}>
          {rows.map(([k, v]) => (
            <div key={k} style={{ display: "contents" }}>
              <dt style={{ color: "var(--ink-3)" }}>{k}</dt>
              <dd style={{ margin: 0 }}>{v ?? <span style={{ color: "var(--ink-3)" }}>not recorded</span>}</dd>
            </div>
          ))}
        </dl>
        {f.systems.length > 0 && (
          <>
            <h4 style={{ font: "600 0.8rem var(--font-sans)", margin: "1rem 0 0.4rem" }}>Systems under test</h4>
            <div className="scroll-x">
              <table className="dtable">
                <thead><tr><th>id</th><th>kind</th><th>latency model</th><th>description</th></tr></thead>
                <tbody>
                  {f.systems.map((s) => (
                    <tr key={s.id}>
                      <td className="mono">{s.id}</td>
                      <td>{s.kind ?? ""}</td>
                      <td>{s.simulated ? <span className="pill warn">simulated {s.sim_latency_ms ?? 0} ms</span> : <span className="pill ok">real</span>}</td>
                      <td>{s.description}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </>
        )}
        {!!c.flags && typeof c.flags === "object" && (
          <details style={{ marginTop: "0.8rem", fontFamily: "var(--font-sans)", fontSize: "0.8rem" }}>
            <summary style={{ cursor: "pointer" }}>All flags of the run</summary>
            <pre className="mono" style={{ fontSize: "0.72rem", overflowX: "auto" }}>{Object.entries(c.flags as Record<string, string>).map(([k, v]) => `-${k}=${v}`).join("\n")}</pre>
          </details>
        )}
      </div>
    </div>
  );
}

function Caveats({ f, extra }: { f: BenchFile; extra?: string[] }) {
  const items = [...(extra ?? []), ...f.notes];
  return (
    <div className="panel">
      <header>Method and caveats</header>
      <div className="body" style={{ fontFamily: "var(--font-sans)", fontSize: "0.8rem" }}>
        <ul style={{ margin: 0, paddingLeft: "1.1rem", listStyle: "disc", display: "grid", gap: "0.35rem" }}>
          <li>Each value is the median over the repetitions recorded for that row. Bars show the median; whiskers show the minimum to maximum.</li>
          <li>Values are drawn exactly as stored in <span className="mono">{f.file}</span>. Nothing is smoothed or extrapolated.</li>
          <li>All systems ran on one host, so clients, servers and git processes compete for the same CPU and disk. Compare systems to each other within a run, not to other hardware.</li>
          {items.map((n, i) => <li key={i}>{n}</li>)}
        </ul>
        {f.warnings.map((w, i) => <p key={i} className="pill warn" style={{ marginTop: "0.5rem" }}>{w}</p>)}
      </div>
    </div>
  );
}

function StatTable({ rows, unit }: { rows: { label: string; s: Summary[string]; sim?: boolean }[]; unit: string }) {
  const base = rows[0]?.s.median;
  return (
    <div className="scroll-x">
      <table className="dtable">
        <thead>
          <tr><th>row</th><th className="n">n</th><th className="n">median ({unit})</th><th className="n">min</th><th className="n">max</th><th className="n">stddev</th><th className="n">95% CI of median</th><th className="n">vs first row</th></tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r.label}>
              <td>{r.label}{r.sim && <span className="pill warn" style={{ marginLeft: "0.4rem" }}>simulated</span>}</td>
              <td className="n">{r.s.n ?? ""}</td>
              <td className="n">{fmtNum(r.s.median)}</td>
              <td className="n">{fmtNum(r.s.min)}</td>
              <td className="n">{fmtNum(r.s.max)}</td>
              <td className="n">{fmtNum(r.s.stddev)}</td>
              <td className="n">{r.s.ci95_lo !== undefined ? `${fmtNum(r.s.ci95_lo)} to ${fmtNum(r.s.ci95_hi)}` : "n < 5"}</td>
              <td className="n">{base && r.s.median !== undefined ? `${(r.s.median / base).toFixed(2)}x` : ""}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function Layout({ chart, side }: { chart: React.ReactNode; side: React.ReactNode }) {
  return (
    <div style={{ display: "grid", gap: "1rem", gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 24rem), 1fr))", alignItems: "start" }}>
      <div style={{ minWidth: 0 }}>{chart}</div>
      <div style={{ display: "grid", gap: "1rem", gridTemplateColumns: "minmax(0, 1fr)", minWidth: 0 }}>{side}</div>
    </div>
  );
}

function WorkloadPanel({ f }: { f: BenchFile }) {
  const workloads = useMemo(() => Array.from(new Set(f.runs.map((r) => r.workload))), [f]);
  const [w, setW] = useState(workloads[0]);
  const wl = workloads.includes(w) ? w : workloads[0];
  const runs = f.runs.filter((r) => r.workload === wl);
  const metrics = useMemo(() => Array.from(new Set(runs.flatMap((r) => Object.keys(r.summary)))).sort(), [runs]);
  const [mm, setM] = useState("");
  const metric = metrics.includes(mm) ? mm : metrics.find((k) => /push|clone|fetch/.test(k)) ?? metrics[0];
  if (!workloads.length) return <div className="empty">This file has no workload runs.</div>;
  const usable = runs.filter((r) => metric && r.summary[metric]);
  const sysOf = (id: string) => f.systems.find((s) => s.id === id);
  const items: BarItem[] = usable.map((r) => {
    const s = r.summary[metric];
    return { label: r.system, value: s.median!, lo: s.min, hi: s.max, note: sysOf(r.system)?.simulated ? `simulated ${sysOf(r.system)?.sim_latency_ms ?? 0} ms` : undefined, muted: !!sysOf(r.system)?.simulated };
  });
  const wdef = f.workloads.find((x) => x.name === wl);
  return (
    <div>
      <div style={{ display: "flex", flexWrap: "wrap", gap: "1rem", marginBottom: "1rem" }}>
        <label className="field">Workload
          <select value={wl} onChange={(e) => setW(e.target.value)}>{workloads.map((x) => <option key={x}>{x}</option>)}</select>
        </label>
        <label className="field">Metric
          <select value={metric} onChange={(e) => setM(e.target.value)}>{metrics.map((x) => <option key={x}>{x}</option>)}</select>
        </label>
      </div>
      {wdef?.description && <p style={{ fontFamily: "var(--font-sans)", fontSize: "0.85rem", color: "var(--ink-2)", maxWidth: "46rem" }}>{wdef.description}{wdef.concurrency ? ` Concurrency: ${wdef.concurrency}.` : ""}</p>}
      <Layout
        chart={
          <figure className="fig" style={{ margin: 0 }}>
            {items.length ? <BarChart items={items} unit={metricUnit(metric) || metric} title={`${wl}: ${metric} by system`} /> : <div className="empty">No data for this metric.</div>}
            <figcaption><b>{metric}</b> by system for workload <b>{wl}</b>. Lower is better for time metrics, higher for throughput metrics.</figcaption>
          </figure>
        }
        side={<Caveats f={f} extra={[ ...(items.some((i) => i.muted) ? ["Grey bars use a simulated latency, which is a model parameter and not a measurement of a real network or object store."] : []), ...runs.filter((r) => r.skipped).map((r) => `${r.system} was skipped: ${r.skipped}`), ...runs.filter((r) => (r.failures ?? 0) > 0).map((r) => `${r.system} had ${r.failures} failed operations in this workload.`)]} />}
      />
      <h4 style={{ font: "600 0.85rem var(--font-sans)", margin: "1.25rem 0 0.4rem" }}>Comparison table for {metric}</h4>
      <StatTable rows={usable.map((r) => ({ label: r.system, s: r.summary[metric], sim: sysOf(r.system)?.simulated }))} unit={metricUnit(metric) || "value"} />
    </div>
  );
}

function ScenarioPanel({ f, scKey }: { f: BenchFile; scKey: string }) {
  const sc = f.scenarios.find((s) => s.key === scKey);
  const rows: ScenarioRow[] = sc?.rows ?? [];
  const metrics = useMemo(() => Array.from(new Set(rows.flatMap((r) => Object.keys(r.summary)))).sort(), [rows]);
  const [mm, setM] = useState("");
  if (!sc) return null;
  if (!rows.length) return <div className="empty">{sc.title}: status {sc.status ?? "unknown"}{sc.reason ? `. ${sc.reason}` : ""}</div>;
  const metric = metrics.includes(mm) ? mm : metrics[0];
  const use = rows.filter((r) => r.summary[metric]);
  return (
    <div>
      <label className="field" style={{ maxWidth: "24rem", marginBottom: "1rem" }}>Metric
        <select value={metric} onChange={(e) => setM(e.target.value)}>{metrics.map((x) => <option key={x}>{x}</option>)}</select>
      </label>
      <Layout
        chart={
          <figure className="fig" style={{ margin: 0 }}>
            <BarChart unit={metricUnit(metric) || metric} title={`${sc.title}: ${metric}`} items={use.map((r) => ({ label: r.label, value: r.summary[metric].median!, lo: r.summary[metric].min, hi: r.summary[metric].max, note: r.system, muted: r.simulated }))} />
            <figcaption><b>{metric}</b> for each {sc.title.toLowerCase()} scenario.</figcaption>
          </figure>
        }
        side={<Caveats f={f} extra={[...(use.some((r) => r.simulated) ? ["Grey bars include a simulated latency or fault model."] : []), ...rows.filter((r) => r.note).map((r) => `${r.label}: ${r.note}`)]} />}
      />
      <div style={{ marginTop: "1rem" }}>
        <StatTable rows={use.map((r) => ({ label: r.label, s: r.summary[metric], sim: r.simulated }))} unit={metricUnit(metric) || "value"} />
      </div>
    </div>
  );
}

function ScalingPanel({ files }: { files: BenchFile[] }) {
  const withScaling = files.filter((f) => f.scaling && f.scaling.series.length);
  const [fi, setFi] = useState(0);
  const [overlay, setOverlay] = useState(false);
  const [logX, setLogX] = useState(false);
  const f = withScaling[Math.min(fi, withScaling.length - 1)];
  return (
    <div>
      <p style={{ maxWidth: "46rem" }}>
        How clone and push throughput change as replicas are added. Our points come from the scaling experiment in the selected result file. The optional overlay draws the article&apos;s published
        curves for orientation only.
      </p>
      {!f || !f.scaling ? (
        <div className="empty">
          <strong>No scaling measurements yet.</strong> The scaling panel reads the <span className="mono">scaling</span> object of a result file written by the benchmark harness. Run{" "}
          <span className="mono">go run ./benchmarks/cmd/bench -experiment scaling</span> and reload. Until then the reference curves can still be shown for context.
          <div style={{ marginTop: "0.8rem" }}>
            <label style={{ display: "inline-flex", gap: "0.5rem", alignItems: "center" }}>
              <input type="checkbox" checked={overlay} onChange={(e) => setOverlay(e.target.checked)} /> Show the article&apos;s reference curves
            </label>
          </div>
          {overlay && <ScalingCharts f={null} overlay logX={false} />}
        </div>
      ) : (
        <>
          <div style={{ display: "flex", flexWrap: "wrap", gap: "1.25rem", alignItems: "end", marginBottom: "1rem" }}>
            {withScaling.length > 1 && (
              <label className="field">Result file
                <select value={fi} onChange={(e) => setFi(+e.target.value)}>{withScaling.map((x, i) => <option key={x.file} value={i}>{x.file}</option>)}</select>
              </label>
            )}
            <label style={{ display: "inline-flex", gap: "0.5rem", alignItems: "center", fontFamily: "var(--font-sans)", fontSize: "0.85rem" }}>
              <input type="checkbox" checked={overlay} onChange={(e) => setOverlay(e.target.checked)} /> Overlay the article&apos;s published curves (reference)
            </label>
            <label style={{ display: "inline-flex", gap: "0.5rem", alignItems: "center", fontFamily: "var(--font-sans)", fontSize: "0.85rem" }}>
              <input type="checkbox" checked={logX} onChange={(e) => setLogX(e.target.checked)} /> Log x axis
            </label>
          </div>
          <Layout
            chart={<ScalingCharts f={f} overlay={overlay} logX={logX} />}
            side={
              <>
                <div className="panel">
                  <header>Experiment</header>
                  <div className="body" style={{ fontFamily: "var(--font-sans)", fontSize: "0.8rem" }}>
                    <p style={{ margin: 0 }}>
                      Replica counts {f.scaling.replicas.join(", ")}. Window {f.scaling.windowSeconds ?? "n/a"} s after {f.scaling.warmupSeconds ?? "n/a"} s warmup. {f.scaling.pushClients ?? "n/a"} push clients and{" "}
                      {f.scaling.clonePerReplica ?? "n/a"} clone clients per replica. {f.scaling.repo}
                    </p>
                    {f.scaling.caveat && <p className="pill warn" style={{ whiteSpace: "normal", marginTop: "0.6rem" }}>{f.scaling.caveat}</p>}
                  </div>
                </div>
                <Caveats f={f} extra={["Our replica counts are scaled down to what one host can run. Every node and client shares that host, so curves bend where CPU saturates, not where the architecture does.", ...f.scaling.series.filter((s) => s.system.simulated).map((s) => `${s.system.id} uses a simulated latency of ${s.system.sim_latency_ms ?? 0} ms (a model parameter).`), ...(overlay ? ["The reference charts are the article's published curves as read from the figures (approximate, see docs/research-notes.md section 9.2). They come from a different system, hardware and scale and are not our results."] : [])]} />
              </>
            }
          />
        </>
      )}
    </div>
  );
}

function ScalingCharts({ f, overlay, logX }: { f: BenchFile | null; overlay: boolean; logX: boolean }) {
  const defs = [
    { key: "clones_per_min" as const, title: "Clones per minute" },
    { key: "pushes_per_min" as const, title: "Pushes per minute" },
  ];
  return (
    <div style={{ display: "grid", gap: "1.5rem", gridTemplateColumns: "minmax(0, 1fr)" }}>
      {defs.map((d) => {
        const series: Series[] = (f?.scaling?.series ?? []).map((s, i) => ({
          id: s.system.id,
          label: s.system.id,
          tone: i,
          points: s.points.filter((p) => p.summary[d.key]).map((p) => ({ x: p.replicas, y: p.summary[d.key].median!, lo: p.summary[d.key].min, hi: p.summary[d.key].max })),
        }));
        const ref: Series[] = REF[d.key].map((r, i) => ({ id: r.id, label: r.label, tone: 4 + i, dashed: true, points: REF_X.map((x, k) => ({ x, y: r.y[k] })) }));
        return (
          <figure className="fig" key={d.key} style={{ margin: 0 }}>
            <LineChart series={series} xLabel="replicas" yLabel={d.title.toLowerCase()} logX={logX} title={`${d.title} against replica count`} />
            <figcaption>
              <b>{d.title}</b> against number of replicas: our measurements (median, whiskers min to max).
            </figcaption>
            {overlay && (
              <div style={{ marginTop: "1rem", paddingTop: "0.8rem", borderTop: "1px dashed var(--rule)" }}>
                <div className="pill warn" style={{ marginBottom: "0.4rem" }}>Reference only: the article&apos;s published curves, not our results</div>
                <LineChart series={ref} xLabel="replicas (different scale from ours)" yLabel={d.title.toLowerCase()} logX={false} title={`Article reference: ${d.title} against replica count`} />
                <figcaption>Approximate readings of the article&apos;s two charts (docs/research-notes.md section 9.2), on their own axes. Different system, hardware and scale; shown for shape only.</figcaption>
              </div>
            )}
          </figure>
        );
      })}
    </div>
  );
}

export function BenchmarkExplorer({ files, dir }: { files: BenchFile[]; dir: string }) {
  const [fi, setFi] = useState(0);
  const f = files[Math.min(fi, files.length - 1)];
  const tabs = [
    ["workloads", "Workloads", f?.runs.length ? true : false],
    ["wal_persistence", "WAL persistence", f?.scenarios.some((s) => s.key === "wal_persistence")],
    ["replication_lag", "Replication lag", f?.scenarios.some((s) => s.key === "replication_lag")],
    ["recovery", "Recovery", f?.scenarios.some((s) => s.key === "recovery")],
    ["compaction", "Compaction", f?.scenarios.some((s) => s.key === "compaction")],
    ["scaling", "Scaling", true],
  ] as const;
  const avail = tabs.filter((t) => t[2]);
  const [tab, setTab] = useState<string>("workloads");
  const cur = avail.some((t) => t[0] === tab) ? tab : avail[0]?.[0] ?? "scaling";
  if (!files.length) {
    return (
      <div style={{ display: "grid", gap: "2rem", gridTemplateColumns: "minmax(0, 1fr)" }}>
        <div className="empty">
          <strong>No benchmark results found.</strong> The site looked for <span className="mono">*.json</span> files in <span className="mono">{dir}</span> and found none. Results are written by the harness; nothing is
          shown until a real run exists. Run <span className="mono">go run ./benchmarks/cmd/bench -profile quick</span> from the repository root, then reload this page.
        </div>
        <section>
          <h3 style={{ font: "600 1.1rem var(--font-sans)", margin: "0 0 0.5rem" }}>Scaling</h3>
          <ScalingPanel files={[]} />
        </section>
      </div>
    );
  }
  return (
    <div>
      <div style={{ display: "flex", flexWrap: "wrap", gap: "1rem", alignItems: "end", marginBottom: "1rem" }}>
        {files.length > 1 && (
          <label className="field">Result file
            <select value={fi} onChange={(e) => setFi(+e.target.value)}>{files.map((x, i) => <option key={x.file} value={i}>{x.name} ({x.file})</option>)}</select>
          </label>
        )}
        <div role="tablist" aria-label="Benchmark sections" style={{ display: "flex", gap: "0.25rem", flexWrap: "wrap" }}>
          {avail.map(([k, label]) => (
            <button key={k} role="tab" aria-selected={cur === k} className="btn" style={cur === k ? { borderColor: "var(--accent)", color: "var(--accent)" } : undefined} onClick={() => setTab(k)}>{label}</button>
          ))}
        </div>
      </div>
      <div style={{ display: "grid", gap: "1.5rem", gridTemplateColumns: "minmax(0, 1fr)" }}>
        <RunCard f={f} />
        {cur === "workloads" && <WorkloadPanel f={f} />}
        {["wal_persistence", "replication_lag", "recovery", "compaction"].includes(cur) && <ScenarioPanel f={f} scKey={cur} />}
        {cur === "scaling" && <ScalingPanel files={files} />}
      </div>
    </div>
  );
}

export type { RunRow };
