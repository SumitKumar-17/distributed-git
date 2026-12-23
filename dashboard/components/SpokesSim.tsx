"use client";

import { useEffect, useMemo, useRef, useState } from "react";

// Analytic model, not a measurement.
// Each replica i has a one-way latency L_i = L * (1 + v * u_i), where u_i in [0,1) is a fixed
// pseudo-random value per replica and v is the spread slider. A stage is one round trip to every
// replica and finishes when the slowest replica has answered: stage time = 2 * max_i L_i.
// UPLOAD is one such stage (packs fan out in parallel). The reference transaction is three
// stages (PREPARE, LOCK, COMMIT), which is the three round trips of a three-phase commit.
// Processing time, bandwidth and queueing are ignored.
const STAGES = ["UPLOAD", "PREPARE", "LOCK", "COMMIT"] as const;
const COLORS = ["var(--ink-3)", "var(--accent)", "var(--warn)", "var(--ok)"];

function u(i: number) {
  let x = (i + 1) * 2654435761;
  x = (x ^ (x >>> 15)) >>> 0;
  x = Math.imul(x, 2246822519) >>> 0;
  x = (x ^ (x >>> 13)) >>> 0;
  return (x % 10000) / 10000;
}

function model(n: number, L: number, v: number) {
  const lat = Array.from({ length: n }, (_, i) => L * (1 + v * u(i)));
  const rtt = lat.map((l) => 2 * l);
  const stage = Math.max(...rtt);
  return { lat, rtt, stage, refTxn: 3 * stage, total: 4 * stage };
}

export function SpokesSim() {
  const [n, setN] = useState(5);
  const [L, setL] = useState(20);
  const [v, setV] = useState(0.5);
  const [speed, setSpeed] = useState(0.25);
  const [t, setT] = useState(0);
  const [running, setRunning] = useState(true);
  const m = useMemo(() => model(n, L, v), [n, L, v]);
  const raf = useRef<number | null>(null);
  const last = useRef<number | null>(null);
  const [reduced, setReduced] = useState(false);
  useEffect(() => setReduced(window.matchMedia("(prefers-reduced-motion: reduce)").matches), []);

  useEffect(() => {
    if (!running || reduced) return;
    const tick = (ts: number) => {
      if (last.current !== null) {
        const dt = (ts - last.current) * speed;
        setT((p) => (p + dt) % (m.total * 1.25 + 1));
      }
      last.current = ts;
      raf.current = requestAnimationFrame(tick);
    };
    raf.current = requestAnimationFrame(tick);
    return () => {
      if (raf.current) cancelAnimationFrame(raf.current);
      last.current = null;
    };
  }, [running, speed, m.total, reduced]);

  const shown = Math.min(n, 10);
  const W = 960;
  const left = 110;
  const right = 20;
  const span = m.total * 1.05;
  const X = (ms: number) => left + (ms / span) * (W - left - right);
  const rowH = 22;
  const top = 34;
  const H = top + shown * rowH + 40;
  const tNow = reduced ? m.total : t;
  const curStage = Math.min(3, Math.floor(tNow / m.stage));
  const done = tNow >= m.total;

  // curve of ref transaction latency vs replica count under the same model
  const curve = useMemo(() => [1, 3, 5, 10, 25, 50, 75, 100].map((k) => ({ k, ms: model(k, L, v).refTxn })), [L, v]);
  const cmax = Math.max(...curve.map((c) => c.ms));

  return (
    <div className="diagram">
      <div className="caption-box" style={{ borderTop: 0, background: "var(--warn-soft)", color: "var(--ink)", fontFamily: "var(--font-sans)", fontSize: "0.82rem" }}>
        <strong>Analytic model, not a measurement.</strong> Commit latency = three round trips, each bounded by the slowest replica, with a fixed per-replica latency spread. No hardware was involved. The
        article&apos;s simulator makes the same qualitative point: more replicas and higher latency lower commit throughput.
      </div>
      <div style={{ display: "grid", gap: "0.9rem 1.5rem", gridTemplateColumns: "repeat(auto-fit, minmax(14rem, 1fr))", padding: "0.9rem 1rem", borderTop: "1px solid var(--rule)", borderBottom: "1px solid var(--rule)", background: "var(--paper-2)" }}>
        <label className="field">
          <span>Replicas: <b className="num">{n}</b></span>
          <input type="range" min={1} max={100} value={n} onChange={(e) => setN(+e.target.value)} />
        </label>
        <label className="field">
          <span>One-way latency: <b className="num">{L} ms</b></span>
          <input type="range" min={1} max={200} value={L} onChange={(e) => setL(+e.target.value)} />
        </label>
        <label className="field">
          <span>Latency spread across replicas: <b className="num">{Math.round(v * 100)}%</b></span>
          <input type="range" min={0} max={200} value={v * 100} onChange={(e) => setV(+e.target.value / 100)} />
        </label>
        <label className="field">
          <span>Playback speed: <b className="num">{speed.toFixed(2)}x</b></span>
          <input type="range" min={0.01} max={1} step={0.01} value={speed} onChange={(e) => setSpeed(+e.target.value)} />
        </label>
      </div>
      <div className="stage">
        <svg viewBox={`0 0 ${W} ${H}`} role="img" aria-label={`Timeline of one push across ${n} replicas. Reference transaction takes ${m.refTxn.toFixed(0)} ms in this model.`}>
          {STAGES.map((s, k) => (
            <g key={s}>
              <rect x={X(k * m.stage)} y={6} width={Math.max(X((k + 1) * m.stage) - X(k * m.stage), 1)} height={18} style={{ fill: COLORS[k], opacity: 0.18 }} />
              <text x={X(k * m.stage) + 4} y={19} style={{ fontSize: 10.5, fontWeight: 600, fontFamily: "var(--font-sans)", fill: "var(--ink)" }}>{s}</text>
            </g>
          ))}
          {Array.from({ length: shown }, (_, i) => {
            const idx = n <= 10 ? i : Math.round((i / (shown - 1)) * (n - 1));
            const rtt = m.rtt[idx];
            return (
              <g key={i}>
                <text x={left - 8} y={top + i * rowH + 13} textAnchor="end" style={{ fontSize: 10, fontFamily: "var(--font-mono)", fill: "var(--ink-3)" }}>
                  r{idx + 1} {m.lat[idx].toFixed(0)}ms
                </text>
                {STAGES.map((_, k) => {
                  const s0 = k * m.stage;
                  const prog = Math.max(0, Math.min(1, (tNow - s0) / rtt));
                  return (
                    <g key={k}>
                      <rect x={X(s0)} y={top + i * rowH + 3} width={Math.max(X(s0 + rtt) - X(s0), 0.5)} height={rowH - 8} style={{ fill: "none", stroke: COLORS[k], strokeWidth: 0.75, opacity: 0.5 }} />
                      <rect x={X(s0)} y={top + i * rowH + 3} width={Math.max((X(s0 + rtt) - X(s0)) * prog, 0)} height={rowH - 8} style={{ fill: COLORS[k], opacity: 0.85 }} />
                    </g>
                  );
                })}
              </g>
            );
          })}
          {n > shown && <text x={left - 8} y={top + shown * rowH + 14} textAnchor="end" style={{ fontSize: 10, fontFamily: "var(--font-sans)", fill: "var(--ink-3)" }}>{`showing ${shown} of ${n} replicas`}</text>}
          <line x1={X(Math.min(tNow, span))} x2={X(Math.min(tNow, span))} y1={4} y2={top + shown * rowH} style={{ stroke: "var(--ink)", strokeWidth: 1.5 }} />
          {[0, 1, 2, 3, 4].map((k) => (
            <text key={k} x={X(k * m.stage)} y={H - 8} textAnchor="middle" style={{ fontSize: 10, fontFamily: "var(--font-mono)", fill: "var(--ink-3)" }}>{(k * m.stage).toFixed(0)} ms</text>
          ))}
        </svg>
      </div>
      <div style={{ display: "grid", gap: "1rem", gridTemplateColumns: "repeat(auto-fit, minmax(12rem, 1fr))", padding: "0.9rem 1rem", borderTop: "1px solid var(--rule)" }}>
        <div className="stat"><div className="v">{m.refTxn.toFixed(0)} ms</div><div className="k">reference transaction (3 round trips, model)</div></div>
        <div className="stat"><div className="v">{m.total.toFixed(0)} ms</div><div className="k">with pack upload stage (model)</div></div>
        <div className="stat"><div className="v">{(1000 / m.refTxn).toFixed(1)}/s</div><div className="k">ceiling for serialized commits on one ref (model)</div></div>
        <div className="stat"><div className="v" style={{ fontSize: "1.1rem" }}>{done ? "committed" : STAGES[curStage]}</div><div className="k">stage at the playhead</div></div>
        <svg viewBox="0 0 220 70" aria-label="Modelled reference transaction latency against replica count" style={{ width: "100%", maxWidth: 260 }}>
          <polyline fill="none" strokeWidth={1.75} style={{ stroke: "var(--accent)" }} points={curve.map((c, k) => `${10 + (k / (curve.length - 1)) * 200},${60 - (c.ms / cmax) * 48}`).join(" ")} />
          {curve.map((c, k) => (
            <circle key={c.k} r={2.5} cx={10 + (k / (curve.length - 1)) * 200} cy={60 - (c.ms / cmax) * 48} style={{ fill: c.k === n ? "var(--fault)" : "var(--accent)" }} />
          ))}
          <text x={10} y={68} style={{ fontSize: 8, fontFamily: "var(--font-sans)", fill: "var(--ink-3)" }}>1</text>
          <text x={210} y={68} textAnchor="end" style={{ fontSize: 8, fontFamily: "var(--font-sans)", fill: "var(--ink-3)" }}>100 replicas</text>
        </svg>
      </div>
      <div className="diagram-ctl">
        <button className="btn primary" onClick={() => setRunning(!running)} aria-pressed={running}>{running ? "Pause" : "Play"}</button>
        <button className="btn" onClick={() => setT(0)}>Restart</button>
        <span style={{ fontSize: "0.75rem", color: "var(--ink-3)" }}>Assumptions: one-way latency L_i = L x (1 + spread x u_i) with fixed u_i per replica; stage time = 2 x max L_i; no processing or bandwidth cost.</span>
      </div>
    </div>
  );
}
