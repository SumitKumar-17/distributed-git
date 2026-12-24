import type { Metadata } from "next";
import { readBenchmarks } from "@/lib/benchmarks";
import { BenchmarkExplorer } from "@/components/BenchmarkExplorer";
import { BenchmarkCaveat, TitleBlock } from "@/components/Paper";

export const metadata: Metadata = { title: "Benchmarks" };
export const dynamic = "force-dynamic";

export default function Page() {
  const { dir, files } = readBenchmarks();
  return (
    <>
      <TitleBlock
        title="Benchmarks"
        dek="Measured results from the reproducible harness, shown with the hardware, configuration and caveats of the run that produced them."
        meta={[`Reading ${dir}`, `${files.length} result file${files.length === 1 ? "" : "s"}`]}
      />
      <div className="wrap" style={{ paddingTop: "2rem" }}>
        <div style={{ maxWidth: "46rem" }}><BenchmarkCaveat /></div>
        <section style={{ maxWidth: "46rem", marginBottom: "2rem" }}>
          <h2 style={{ fontSize: "1.25rem", fontWeight: 600, margin: "0 0 0.4rem" }}>How to read these charts</h2>
          <p style={{ margin: 0, color: "var(--ink-2)" }}>
            Every number comes from a result file and carries the run card above it. Systems marked simulated use a latency model chosen by the harness. The numbers are not comparable to the
            public article&apos;s: different hardware, repository sizes and scale. Where the article&apos;s curves are overlaid, they are labelled as its own.
          </p>
        </section>
        <BenchmarkExplorer files={files} dir={dir} />
        <section style={{ maxWidth: "46rem", marginTop: "3rem" }}>
          <h2 style={{ fontSize: "1.25rem", fontWeight: 600, margin: "0 0 0.4rem" }}>Reproduce</h2>
          <pre className="mono" style={{ background: "var(--code-bg)", border: "1px solid var(--rule)", borderRadius: 4, padding: "0.8rem 1rem", fontSize: "0.8rem", overflowX: "auto" }}>{`# from the repository root
go run ./benchmarks/cmd/bench -profile quick            # workloads and scenarios
go run ./benchmarks/cmd/bench -experiment scaling       # replica scaling study
# results land in benchmarks/results/*.json; set HALYARD_RESULTS_DIR to read another directory`}</pre>
          <p style={{ color: "var(--ink-3)", fontSize: "0.85rem" }}>Flags are documented in benchmarks/README.md. Use a real disk for the scratch directory, not tmpfs.</p>
        </section>
      </div>
    </>
  );
}
