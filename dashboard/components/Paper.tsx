import type { ReactNode } from "react";
import { Toc, type TocItem } from "./Toc";

export function TitleBlock({ title, dek, meta }: { title: string; dek?: ReactNode; meta?: ReactNode[] }) {
  return (
    <div className="wrap">
      <div className="title-block">
        <h1>{title}</h1>
        {dek && <p className="dek">{dek}</p>}
        {meta && (
          <div className="byline">
            {meta.map((m, i) => (
              <span key={i}>{m}</span>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}

export function Paper({ toc, children }: { toc?: TocItem[]; children: ReactNode }) {
  return (
    <div className="wrap">
      <div className={`paper ${toc && toc.length ? "has-toc" : "no-toc"}`}>
        {toc && toc.length > 0 && (
          <div className="toc-col">
            <Toc items={toc} />
          </div>
        )}
        <div className="paper-body prose">{children}</div>
      </div>
    </div>
  );
}

export function Section({ id, title, first, children }: { id: string; title: string; first?: boolean; children: ReactNode }) {
  return (
    <section aria-labelledby={id}>
      <h2 id={id} className={`sec-h ${first ? "first" : ""}`}>
        {title}
      </h2>
      {children}
    </section>
  );
}

export function Aside({ children }: { children: ReactNode }) {
  return <aside className="aside margin">{children}</aside>;
}

export function Figure({ n, caption, children, wide }: { n: number; caption: ReactNode; children: ReactNode; wide?: boolean }) {
  return (
    <figure className={`fig ${wide ? "wide" : ""}`}>
      {children}
      <figcaption>
        <b>Figure {n}.</b> {caption}
      </figcaption>
    </figure>
  );
}

/** Standing caveat shown above any page that quotes or links benchmark numbers. */
export function BenchmarkCaveat() {
  return (
    <div className="offline" role="note" style={{ background: "var(--warn-soft)", borderColor: "color-mix(in srgb, var(--warn) 45%, var(--rule))", margin: "0 0 1.5rem" }}>
      <h2 style={{ color: "var(--warn)" }}>Exploratory numbers, not headline results</h2>
      Every benchmark number on this site comes from a contended exploratory run: the host was shared and its load average was 10 to 14 on 4 cores, so absolute latencies and throughput are inflated and noisy.
      Treat them as a record that the harness works, not as performance claims. The paper&apos;s evaluation tables stay marked pending until a clean run on a quiet machine lands under <span className="mono">benchmarks/results</span>.
      The group commit ablation and a meaningful replica scaling run have not completed.
    </div>
  );
}
