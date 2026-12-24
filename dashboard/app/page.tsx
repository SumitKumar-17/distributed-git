import Link from "next/link";
import { Aside, Figure, Paper, Section, TitleBlock } from "@/components/Paper";
import { DiagramPlayer } from "@/components/DiagramPlayer";
import { sceneById } from "@/lib/scenes-article";

const guarantees = [
  ["Durable and linearized", "An acknowledged push already exists in object storage, and pushes to one repository are ordered by a compare-and-swap on its index."],
  ["Fresh reads", "A node serves a read only after a conditional GET of the index, and fails closed if it cannot check."],
  ["Disposable nodes", "Any node can be deleted and rebuilt from the object store alone: replay the log's pointers, then verify the refs."],
  ["Gossip is a hint", "Datagram loss costs latency, never correctness, because anti-entropy polling runs regardless."],
];

const next = [
  ["/architecture", "Architecture explorer", "Thirteen step-through figures: the Git object graph, three-phase commit, push, WAL publication, CAS races, replication, fetch freshness, geometric compaction and recovery."],
  ["/dashboard", "Live dashboard", "Nodes, replicas, lag and storage from a running coordinator. Shows an offline state when none is running."],
  ["/wal", "WAL explorer", "Inspect a repository index: pointers, compaction frontier and per-replica progress."],
  ["/failures", "Failure simulator", "Kill, wipe, delay gossip and rebuild nodes on the local demo stack."],
  ["/benchmarks", "Benchmarks", "Recorded results with hardware, configuration and caveats beside every chart."],
  ["/docs", "Documentation", "Protocol, design decisions, research notes and blog posts."],
];

export default function Home() {
  return (
    <>
      <TitleBlock
        title="A write-ahead log on object storage, serving Git"
        dek="Halyard is a research implementation of a distributed Git engine whose source of truth is an ordered log in an object store. Servers hold only disposable copies."
        meta={["Research implementation", "Go services, Next.js site", "Independent design, inspired by a public article"]}
      />
      <Paper>
        <Section id="idea" title="The idea" first>
          <Aside>
            Research notes on the original article are kept separate from our own decisions. See <Link href="/docs/research-notes">research notes</Link> and{" "}
            <Link href="/docs/design-decisions">design decisions</Link>.
          </Aside>
          <p>
            Git objects are content addressed, which suits an object store, but a push also moves references, and that needs ordering. Halyard separates
            the two. Packs and log entries are immutable objects written first. A single mutable object per repository, the index, is updated with
            compare-and-swap and decides what is visible and in which order.
          </p>
          <p>
            Every storage node keeps an ordinary bare repository as a cache of that log. If a node dies, another applies the same entries and reaches
            the same state. Placement is a hash, so no routing database has to be correct for data to be safe.
          </p>
          <Figure n={1} wide caption="One push, end to end. Step through it, or open the architecture explorer for the other figures.">
            <DiagramPlayer scene={sceneById("push")} compact />
          </Figure>
        </Section>

        <Section id="guarantees" title="What the system promises">
          <dl style={{ margin: 0 }}>
            {guarantees.map(([k, v]) => (
              <div key={k} style={{ display: "grid", gap: "0.15rem", padding: "0.75rem 0", borderBottom: "1px solid var(--rule-2)" }}>
                <dt style={{ fontWeight: 600 }}>{k}</dt>
                <dd style={{ margin: 0, color: "var(--ink-2)" }}>{v}</dd>
              </div>
            ))}
          </dl>
          <p style={{ marginTop: "1rem" }}>
            Non-goals: multi-repository transactions, per-user identity and TLS (access is static role tokens, see the security page), and a hosting UI. These are the target guarantees from{" "}
            <Link href="/docs/architecture">the architecture document</Link>; known gaps are tracked in the{" "}
            <Link href="/docs/implementation-roadmap">implementation roadmap</Link>.
          </p>
        </Section>

        <Section id="explore" title="Where to look next">
          <ul style={{ listStyle: "none", padding: 0, margin: 0 }}>
            {next.map(([href, t, d]) => (
              <li key={href} style={{ padding: "0.7rem 0", borderBottom: "1px solid var(--rule-2)", margin: 0 }}>
                <Link href={href} style={{ fontWeight: 600 }}>
                  {t}
                </Link>
                <div style={{ color: "var(--ink-2)", fontSize: "0.95rem" }}>{d}</div>
              </li>
            ))}
          </ul>
        </Section>
      </Paper>
    </>
  );
}
