import type { Metadata } from "next";
import { Aside, Figure, Paper, Section, TitleBlock } from "@/components/Paper";
import { DiagramPlayer } from "@/components/DiagramPlayer";
import { ToggleScene } from "@/components/ToggleScene";
import { DagWalk, PackLayout } from "@/components/DagWalk";
import { SpokesSim } from "@/components/SpokesSim";
import { Fleet } from "@/components/Fleet";
import { GeoCompaction } from "@/components/GeoCompaction";
import { sceneById } from "@/lib/scenes-article";

export const metadata: Metadata = { title: "Architecture explorer" };

const toc = [
  { id: "kv", text: "Why not a key/value store", level: 2 as const },
  { id: "spokes", text: "Spokes: three-phase commit", level: 2 as const },
  { id: "simulator", text: "Spokes latency model", level: 2 as const },
  { id: "system", text: "Complete system", level: 2 as const },
  { id: "push", text: "Push flow", level: 2 as const },
  { id: "wal", text: "WAL publication", level: 2 as const },
  { id: "cas", text: "CAS conflict", level: 2 as const },
  { id: "replication", text: "Replication", level: 2 as const },
  { id: "fetch", text: "Fetch and freshness", level: 2 as const },
  { id: "fleet", text: "Fleet as a warm cache", level: 2 as const },
  { id: "compaction", text: "Compaction", level: 2 as const },
  { id: "recovery", text: "Recovery", level: 2 as const },
];

export default function Page() {
  return (
    <>
      <TitleBlock
        title="Architecture explorer"
        dek="Original, step-through diagrams of the problem, the older design Halyard moves away from, and the real protocol. Each caption cites the document section it comes from."
        meta={["Sources: docs/architecture.md, protocol.md, design-decisions.md, research-notes.md", "Object ids such as <sha> are symbolic", "Illustrations are our own"]}
      />
      <Paper toc={toc}>
        <Section id="kv" title="Why not a key/value store" first>
          <Aside>
            <strong>Attribution.</strong> The problem framing follows the public article, as recorded in <code>research-notes.md</code>. The diagrams, graph and numbers here are ours and
            illustrative.
          </Aside>
          <p>
            Git objects are content addressed, so an object-per-key store looks natural. The trouble is traversal: each object names the next only by id.
            Step through a walk and watch the round trips.
          </p>
          <Figure n={1} wide caption="A dependent walk of a small history. Switch to the packfile transport to see why Git ships packs instead of objects.">
            <DagWalk />
          </Figure>
          <p>A packfile also is not laid out like the graph it encodes, which is why we keep a real repository on local disk for every Git operation.</p>
          <Figure n={2} wide caption="Pack order against walk order, for the same fourteen objects.">
            <PackLayout />
          </Figure>
        </Section>

        <Section id="spokes" title="Spokes: three-phase commit">
          <p>
            The architecture Halyard departs from keeps full replicas synchronously consistent. Packs fan out uncoordinated; only the reference update runs a
            three-phase commit with Git&apos;s own reference transactions. One offline replica is tolerated, and costs repair work later.
          </p>
          <Figure n={3} wide caption="Three-phase commit across five replicas. The checkbox takes replica 5 offline.">
            <ToggleScene off={sceneById("3pc")} on={sceneById("3pc-offline")} label="Replica 5 is offline" defaultOn />
          </Figure>
        </Section>

        <Section id="simulator" title="Spokes latency model">
          <p>
            A synchronous design pays for its slowest participant three times per push. The simulator below computes that from a stated model. It is arithmetic, not a measurement,
            and it is labelled that way on purpose.
          </p>
          <Figure n={4} wide caption="Modelled push latency against replica count and one-way latency. Adjust the sliders; every number on this figure follows from the assumptions printed under it.">
            <SpokesSim />
          </Figure>
        </Section>

        <Section id="system" title="Complete system">
          <p>
            Halyard replaces that with five kinds of process around one durable object store: clients, a stateless gateway, storage nodes with disposable repos, a coordinator for health,
            and the store.
          </p>
          <Figure n={5} wide caption="The complete system. Solid lines carry git and object store traffic, dashed lines carry gossip hints and heartbeats.">
            <DiagramPlayer scene={sceneById("system")} />
          </Figure>
        </Section>

        <Section id="push" title="Push flow">
          <p>
            Persist immutable objects first, publish with one conditional write, acknowledge last. The step names are the ones used in the article&apos;s figure, mapped onto our protocol,
            including the one step we have not built yet.
          </p>
          <Figure n={6} wide caption="PUSH, INDEX, UPLOAD, GET, LOCK, PUT, REF TXN. LOCK is git's prepared reference transaction (D14); the index CAS is the cross-node linearization point.">
            <DiagramPlayer scene={sceneById("push")} />
          </Figure>
        </Section>

        <Section id="wal" title="WAL publication">
          <p>
            Only one key is mutable. Everything else is written once under a key derived from content or from a client-supplied idempotency id, which is what makes retries and crashes simple.
          </p>
          <Figure n={7} wide caption="Immutable staging, one conditional write, and what a crash at each point leaves behind.">
            <DiagramPlayer scene={sceneById("wal")} />
          </Figure>
        </Section>

        <Section id="cas" title="CAS conflict">
          <p>
            Two writers hold the same ETag and race. The object store picks one, the other refetches, rebases onto the new log and retries.
          </p>
          <Figure n={8} wide caption="UPLOAD, RACE, CONFLICT, REFETCH, REBASE, RETRY, DONE. Both writers start from index #41 with ETag e0.">
            <DiagramPlayer scene={sceneById("cas")} />
          </Figure>
        </Section>

        <Section id="replication" title="Replication">
          <p>
            Replicas converge by reading the same log. A gossip datagram makes that fast; the conditional GET before each read makes it correct.
          </p>
          <Figure n={9} wide caption="PUSH, COMMIT, GOSSIP, REPLICATE, FETCH, GET 304, SERVE. Tick the box to drop the datagram and follow the GET 200 path.">
            <ToggleScene off={sceneById("replication")} on={sceneById("replication-drop")} label="Drop the UDP gossip datagram" />
          </Figure>
        </Section>

        <Section id="fetch" title="Fetch and freshness">
          <p>A read verifies the index before serving, and fails closed when it cannot.</p>
          <Figure n={10} wide caption="Freshness check with If-None-Match, the 304 fast path, the 200 catch-up path and the fail-closed case.">
            <DiagramPlayer scene={sceneById("fetch")} />
          </Figure>
        </Section>

        <Section id="fleet" title="Fleet as a warm cache">
          <p>
            Because every repository can be rebuilt from the store, nodes treat local copies as a cache: hot repos get many copies, idle ones are evicted, and a request for an evicted repo
            rematerializes it.
          </p>
          <Figure n={11} wide caption="Eight nodes over one object store. The fleet is illustrative; placement uses real rendezvous hashing.">
            <Fleet />
          </Figure>
        </Section>

        <Section id="compaction" title="Compaction">
          <p>
            A long log makes restore slow. Halyard folds runs of small packs into larger ones and records each merge in the log itself, so the log stays a short list of geometrically sized
            pointers: the index holds at most MinMerge plus a logarithm of the total size, whatever the push sizes. See protocol.md for the rule and D15 for the rationale; the earlier size tier rule is superseded.
          </p>
          <Figure n={12} wide caption="The suffix ratio rule: a pointer smaller than a third of everything after it, with at least four pointers from it to the end, absorbs that suffix into one. The frontier marks everything already compacted. Push sizes are illustrative.">
            <GeoCompaction />
          </Figure>
        </Section>

        <Section id="recovery" title="Recovery">
          <p>Local state is a cache. A node that loses its disk reads the index, applies the pointers and verifies the refs before it serves.</p>
          <Figure n={13} wide caption="Rebuilding a node from the object store alone.">
            <DiagramPlayer scene={sceneById("recovery")} />
          </Figure>
        </Section>
      </Paper>
    </>
  );
}
