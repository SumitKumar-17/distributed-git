"use client";

import { useEffect, useState, type ReactNode } from "react";

export interface FigStep {
  title: string;
  body: ReactNode;
  ref: string;
}

/** Shared chrome for custom figures: stage, controls, step dots, caption. */
export function StepFigure({
  steps,
  render,
  extra,
  hint,
  resetKey,
}: {
  steps: FigStep[];
  render: (i: number) => ReactNode;
  extra?: ReactNode;
  hint?: string;
  resetKey?: string;
}) {
  const [i, setI] = useState(0);
  const [playing, setPlaying] = useState(false);
  const last = steps.length - 1;
  useEffect(() => {
    setI(0);
    setPlaying(false);
  }, [resetKey]);
  useEffect(() => {
    if (!playing) return;
    const t = setTimeout(() => (i >= last ? setPlaying(false) : setI(i + 1)), 4500);
    return () => clearTimeout(t);
  }, [playing, i, last]);
  const s = steps[Math.min(i, last)];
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
    <div className="diagram" onKeyDown={key}>
      {extra && <div style={{ padding: "0.6rem 0.8rem", borderBottom: "1px solid var(--rule)", background: "var(--paper-2)", fontFamily: "var(--font-sans)", fontSize: "0.82rem" }}>{extra}</div>}
      <div className="stage">{render(i)}</div>
      <div className="diagram-ctl" role="group" aria-label="Step controls">
        <button className="btn" onClick={() => { setPlaying(false); setI(Math.max(0, i - 1)); }} disabled={i === 0}>
          Back
        </button>
        <button className="btn primary" onClick={() => (i >= last ? (setI(0), setPlaying(true)) : setPlaying(!playing))} aria-pressed={playing}>
          {playing ? "Pause" : i >= last ? "Replay" : "Play"}
        </button>
        <button className="btn" onClick={() => { setPlaying(false); setI(Math.min(last, i + 1)); }} disabled={i === last}>
          Next
        </button>
        <div className="dots" role="tablist" aria-label="Steps">
          {steps.map((st, k) => (
            <button key={k} role="tab" aria-selected={k === i} aria-current={k === i ? "step" : undefined} className={k < i ? "done" : ""} title={st.title} onClick={() => { setPlaying(false); setI(k); }}>
              {k + 1}
            </button>
          ))}
        </div>
        {hint && <span style={{ fontSize: "0.72rem", color: "var(--ink-3)" }}>{hint}</span>}
      </div>
      <div className="caption-box" aria-live="polite">
        <h3>
          <span className="num" style={{ color: "var(--ink-3)", marginRight: "0.5rem" }}>
            {i + 1}/{steps.length}
          </span>
          {s.title}
        </h3>
        <p>{s.body}</p>
        <div className="ref">{s.ref}</div>
      </div>
    </div>
  );
}
