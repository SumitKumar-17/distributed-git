"use client";

import { useEffect, useId, useMemo, useRef, useState } from "react";
import type { DEdge, DNode, Flow, Scene } from "@/lib/scenes";

const pathD = (pts: [number, number][]) => pts.map((p, i) => `${i ? "L" : "M"}${p[0]} ${p[1]}`).join(" ");

function labelAnchor(pts: [number, number][]): [number, number] {
  let best = 0;
  let bi = 0;
  for (let i = 0; i < pts.length - 1; i++) {
    const d = Math.hypot(pts[i + 1][0] - pts[i][0], pts[i + 1][1] - pts[i][1]);
    if (d > best) {
      best = d;
      bi = i;
    }
  }
  return [(pts[bi][0] + pts[bi + 1][0]) / 2, (pts[bi][1] + pts[bi + 1][1]) / 2];
}

function useReducedMotion() {
  const [r, setR] = useState(false);
  useEffect(() => {
    const m = window.matchMedia("(prefers-reduced-motion: reduce)");
    setR(m.matches);
    const f = () => setR(m.matches);
    m.addEventListener("change", f);
    return () => m.removeEventListener("change", f);
  }, []);
  return r;
}

function NodeView({ n, cls, lines }: { n: DNode; cls: string; lines: string[] }) {
  const y0 = n.sub ? 52 : 38;
  return (
    <g className={`d-node kind-${n.kind} ${cls}`}>
      <rect className="box" x={n.x} y={n.y} width={n.w} height={n.h} rx={4} />
      <text className="t" x={n.x + 12} y={n.y + 22}>
        {n.label}
      </text>
      {n.sub && (
        <text className="s" x={n.x + 12} y={n.y + 37}>
          {n.sub}
        </text>
      )}
      {lines.map((l, i) => (
        <text key={i} className="l" x={n.x + 12} y={n.y + y0 + i * 14} style={{ whiteSpace: "pre" }}>
          {l}
        </text>
      ))}
    </g>
  );
}

function FlowView({ f, edge, id, still, shift }: { f: Flow; edge: DEdge; id: string; still: boolean; shift: number }) {
  const pts = f.rev ? [...edge.pts].reverse() : edge.pts;
  const d = pathD(pts);
  const tone = f.bad ? "bad" : "active";
  const [lx, ly0] = labelAnchor(pts);
  const ly = ly0 + shift * 24;
  const w = f.label ? f.label.length * 6.3 + 14 : 0;
  return (
    <g>
      <path d={d} className={`d-edge ${tone}`} markerEnd={`url(#${id}-${f.bad ? "bad" : "act"})`} strokeLinejoin="round" />
      {!still &&
        [0, 0.55, 1.1].map((delay, i) => (
          <circle key={i} r={i === 0 ? 4.5 : 3} className={`d-packet ${f.bad ? "bad" : ""}`} opacity={i === 0 ? 1 : 0.5 - i * 0.15}>
            <animateMotion dur="2.2s" begin={`${delay}s`} repeatCount="indefinite" path={d} calcMode="linear" />
          </circle>
        ))}
      {f.label && (
        <g className={`d-elabel ${f.bad ? "bad" : ""}`}>
          <rect x={lx - w / 2} y={ly - 10} width={w} height={20} rx={3} />
          <text x={lx} y={ly + 4} textAnchor="middle">
            {f.label}
          </text>
        </g>
      )}
    </g>
  );
}

export function DiagramPlayer({ scene, compact = false, autoPlay = false }: { scene: Scene; compact?: boolean; autoPlay?: boolean }) {
  const [i, setI] = useState(0);
  const [playing, setPlaying] = useState(autoPlay);
  const reduced = useReducedMotion();
  const rid = useId().replace(/[^a-zA-Z0-9]/g, "");
  const last = scene.steps.length - 1;
  const rootRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    setI(0);
  }, [scene.id]);

  useEffect(() => {
    if (!playing) return;
    const t = setTimeout(() => {
      if (i >= last) setPlaying(false);
      else setI(i + 1);
    }, 5200);
    return () => clearTimeout(t);
  }, [playing, i, last]);

  const step = scene.steps[Math.min(i, last)];
  const edgeMap = useMemo(() => new Map(scene.edges.map((e) => [e.id, e])), [scene]);

  // Carry state forward: node text set in earlier steps persists until overridden.
  const lineState = useMemo(() => {
    const acc: Record<string, string[]> = {};
    for (let k = 0; k <= Math.min(i, last); k++) Object.assign(acc, scene.steps[k].set ?? {});
    return acc;
  }, [scene, i, last]);

  const flowSet = new Set((step.flows ?? []).map((f) => f.e));

  function key(e: React.KeyboardEvent) {
    if (e.key === "ArrowRight") {
      e.preventDefault();
      setPlaying(false);
      setI(Math.min(last, i + 1));
    } else if (e.key === "ArrowLeft") {
      e.preventDefault();
      setPlaying(false);
      setI(Math.max(0, i - 1));
    }
  }

  return (
    <div className="diagram" ref={rootRef} onKeyDown={key}>
      <div className="stage">
        <svg viewBox={`0 0 ${scene.w} ${scene.h}`} role="img" aria-label={`${scene.title}. Step ${i + 1} of ${scene.steps.length}: ${step.title}`}>
          <defs>
            <marker id={`${rid}-act`} viewBox="0 0 10 10" refX="9" refY="5" markerWidth="8" markerHeight="8" orient="auto">
              <path d="M0 1 L10 5 L0 9z" style={{ fill: "var(--accent)" }} />
            </marker>
            <marker id={`${rid}-bad`} viewBox="0 0 10 10" refX="9" refY="5" markerWidth="8" markerHeight="8" orient="auto">
              <path d="M0 1 L10 5 L0 9z" style={{ fill: "var(--fault)" }} />
            </marker>
          </defs>
          {scene.edges.map((e) => (
            <path key={e.id} d={pathD(e.pts)} className={`d-edge ${e.dashed ? "dashed" : ""}`} strokeLinejoin="round" style={flowSet.has(e.id) ? { opacity: 0.35 } : undefined} />
          ))}
          {scene.nodes.map((n) => {
            const cls = step.fault?.includes(n.id) ? "fault" : step.ok?.includes(n.id) ? "ok" : step.active?.includes(n.id) ? "active" : step.dim?.includes(n.id) ? "dim" : "";
            return <NodeView key={n.id} n={n} cls={cls} lines={lineState[n.id] ?? n.lines ?? []} />;
          })}
          {(step.flows ?? []).map((f, k) => (
            <FlowView key={`${i}-${k}-${f.e}`} f={f} edge={edgeMap.get(f.e)!} id={rid} still={reduced} shift={(step.flows ?? []).slice(0, k).filter((g) => g.e === f.e && g.label).length} />
          ))}
        </svg>
      </div>
      <div className="diagram-ctl" role="group" aria-label="Step controls">
        <button className="btn" onClick={() => { setPlaying(false); setI(Math.max(0, i - 1)); }} disabled={i === 0} aria-label="Previous step">
          Back
        </button>
        <button
          className="btn primary"
          onClick={() => {
            if (i >= last) {
              setI(0);
              setPlaying(true);
            } else setPlaying(!playing);
          }}
          aria-pressed={playing}
        >
          {playing ? "Pause" : i >= last ? "Replay" : "Play"}
        </button>
        <button className="btn" onClick={() => { setPlaying(false); setI(Math.min(last, i + 1)); }} disabled={i === last} aria-label="Next step">
          Next
        </button>
        <div className="dots" role="tablist" aria-label="Steps">
          {scene.steps.map((s, k) => (
            <button key={k} role="tab" aria-selected={k === i} aria-current={k === i ? "step" : undefined} className={k < i ? "done" : ""} title={s.title} onClick={() => { setPlaying(false); setI(k); }}>
              {k + 1}
            </button>
          ))}
        </div>
        {!compact && <span style={{ fontSize: "0.72rem", color: "var(--ink-3)" }}>Arrow keys step through</span>}
      </div>
      <div className="caption-box" aria-live="polite">
        <h3>
          <span className="num" style={{ color: "var(--ink-3)", marginRight: "0.5rem" }}>
            {i + 1}/{scene.steps.length}
          </span>
          {step.title}
        </h3>
        <p>{step.body}</p>
        <div className="ref">{step.ref}</div>
      </div>
    </div>
  );
}
