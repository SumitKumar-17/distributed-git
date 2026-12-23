// Architecture scenes. Every step is tied to a named section of docs/protocol.md,
// docs/architecture.md or docs/design-decisions.md. Object ids such as <sha> and <id>
// are left symbolic on purpose: these diagrams explain the protocol, they do not show measurements.

export type Kind = "client" | "gateway" | "node" | "store" | "mutable" | "object" | "coord" | "actor";

export interface DNode {
  id: string;
  x: number;
  y: number;
  w: number;
  h: number;
  label: string;
  sub?: string;
  kind: Kind;
  lines?: string[];
}
export interface DEdge {
  id: string;
  pts: [number, number][];
  dashed?: boolean;
}
export interface Flow {
  e: string;
  label?: string;
  rev?: boolean;
  bad?: boolean;
}
export interface Step {
  title: string;
  body: string;
  ref: string;
  active?: string[];
  ok?: string[];
  fault?: string[];
  dim?: string[];
  flows?: Flow[];
  set?: Record<string, string[]>;
}
export interface Scene {
  id: string;
  title: string;
  blurb: string;
  w: number;
  h: number;
  nodes: DNode[];
  edges: DEdge[];
  steps: Step[];
}

export const nd = (id: string, x: number, y: number, w: number, h: number, label: string, kind: Kind, sub?: string, lines?: string[]): DNode => ({
  id,
  x,
  y,
  w,
  h,
  label,
  kind,
  sub,
  lines,
});

export const STORE_LINES = ["index.json   (mutable, CAS)", "wal/<id>.wal", "packs/<sha>.pack"];

export function baseNodes(over: Record<string, Partial<DNode>> = {}): DNode[] {
  const list = [
    nd("client", 20, 190, 110, 80, "Git client", "client", "smart HTTP"),
    nd("gw", 210, 190, 130, 80, "Gateway", "gateway", "stateless", ["rendezvous routing"]),
    nd("A", 430, 30, 150, 100, "node-a", "node", "primary, rank 0", ["bare repo (local)"]),
    nd("B", 430, 190, 150, 100, "node-b", "node", "replica, rank 1", ["bare repo (local)"]),
    nd("C", 430, 350, 150, 100, "node-c", "node", "replica, rank 2", ["bare repo (local)"]),
    nd("store", 730, 30, 210, 420, "Object store", "store", "S3 / MinIO / filesystem", STORE_LINES),
    nd("coord", 210, 370, 130, 70, "Coordinator", "coord", "registry, health"),
  ];
  return list.map((n) => ({ ...n, ...(over[n.id] ?? {}) }));
}

export const baseEdges: DEdge[] = [
  { id: "cg", pts: [[130, 230], [210, 230]] },
  { id: "gA", pts: [[340, 215], [375, 215], [375, 75], [430, 75]] },
  { id: "gB", pts: [[340, 230], [430, 240]] },
  { id: "gC", pts: [[340, 245], [375, 245], [375, 400], [430, 400]] },
  { id: "sA", pts: [[580, 80], [730, 80]] },
  { id: "sB", pts: [[580, 240], [730, 240]] },
  { id: "sC", pts: [[580, 400], [730, 400]] },
  { id: "gAB", pts: [[505, 130], [505, 190]], dashed: true },
  { id: "gBC", pts: [[505, 290], [505, 350]], dashed: true },
  { id: "gAC", pts: [[580, 55], [650, 55], [650, 425], [580, 425]], dashed: true },
  { id: "hA", pts: [[430, 110], [410, 110], [410, 415], [340, 415]], dashed: true },
  { id: "hB", pts: [[430, 270], [410, 270]], dashed: true },
  { id: "hC", pts: [[430, 430], [340, 430]], dashed: true },
];

// ---------------------------------------------------------------- system
const system: Scene = {
  id: "system",
  title: "Complete system",
  blurb: "Five kinds of process around one durable object store.",
  w: 960,
  h: 480,
  nodes: baseNodes(),
  edges: baseEdges,
  steps: [
    {
      title: "Clients speak ordinary Git",
      body: "Any Git client talks smart HTTP to the gateway. There is no custom client, and the gateway holds no repository state, so it can be restarted or replicated freely.",
      ref: "architecture.md: Components, Gateway",
      active: ["client", "gw"],
      flows: [{ e: "cg", label: "git" }],
    },
    {
      title: "Placement is a pure function",
      body: "The gateway ranks the healthy nodes for a repository with rendezvous (highest random weight) hashing. Rank 0 is the preferred primary, the next ranks are warm replicas. If a node fails the gateway moves to the next rank.",
      ref: "design-decisions.md: D10 Placement",
      active: ["gw", "A"],
      flows: [{ e: "gA", label: "rank 0" }, { e: "gB", label: "rank 1" }, { e: "gC", label: "rank 2" }],
      set: { gw: ["rank = hash(repo, node)"] },
    },
    {
      title: "Nodes hold disposable bare repos",
      body: "A storage node keeps repositories as ordinary bare repos on local disk and shells out to the upstream git binary for receive-pack and upload-pack. The local copy is a cache of the log, never the source of truth.",
      ref: "design-decisions.md: D11 Local storage and Git",
      active: ["A", "B", "C"],
      set: { A: ["git receive-pack", "git upload-pack"], B: ["git upload-pack", "applies WAL in order"], C: ["git upload-pack", "applies WAL in order"] },
    },
    {
      title: "The object store is the source of truth",
      body: "Every durable fact lives in the object store. Every key is write-once except index.json, which is updated only by compare-and-swap. Acknowledged pushes exist here before the client hears about them.",
      ref: "protocol.md: Object store layout; design-decisions.md: D1",
      active: ["store"],
      flows: [{ e: "sA", label: "PUT, PutIf" }, { e: "sB", label: "GET, 304" }, { e: "sC", label: "GET, 304" }],
    },
    {
      title: "Gossip is only a hint",
      body: "After publishing, a node sends a small UDP datagram naming the repo and new sequence number. Receivers dedupe it and verify against the object store. A lost datagram costs latency because a periodic anti-entropy poll runs regardless.",
      ref: "protocol.md: Gossip datagram; design-decisions.md: D7",
      active: ["A", "B", "C"],
      flows: [{ e: "gAB", label: "hint" }, { e: "gBC", label: "hint" }],
    },
    {
      title: "The coordinator is off the correctness path",
      body: "Nodes heartbeat the coordinator every second. It exposes the healthy set and aggregated status for the dashboard. Because placement is a pure function of that set and correctness comes from the index CAS, losing the coordinator does not lose or corrupt data.",
      ref: "architecture.md: Coordinator; admin-api.md: Coordinator API",
      active: ["coord"],
      flows: [{ e: "hA", label: "heartbeat 1s" }, { e: "hB" }, { e: "hC" }],
    },
  ],
};

// ---------------------------------------------------------------- fetch
const fetchScene: Scene = {
  id: "fetch",
  title: "git fetch",
  blurb: "Verify freshness against the index before serving any read.",
  w: 960,
  h: 480,
  nodes: baseNodes({ B: { sub: "serving the read", lines: ["applied_seq = 41"] } }),
  edges: baseEdges,
  steps: [
    {
      title: "A fetch lands on a node",
      body: "Reads can be served by any replica, not just the primary. The gateway routes git-upload-pack to a healthy node by rendezvous rank.",
      ref: "architecture.md: Gateway; Data flows, Fetch",
      active: ["client", "gw", "B"],
      flows: [{ e: "cg", label: "git fetch" }, { e: "gB", label: "upload-pack" }],
    },
    {
      title: "Freshness check: conditional GET",
      body: "Before serving, the node asks the object store whether index.json changed since the ETag it last applied. This is one small conditional request, not a read of the data.",
      ref: "design-decisions.md: D8 Freshness before reads; protocol.md: Replica state",
      active: ["B", "store"],
      flows: [{ e: "sB", label: "GET index If-None-Match e41" }],
    },
    {
      title: "304 Not Modified: serve now",
      body: "The local repository is current, so the node runs upload-pack directly against its local bare repo. The common case costs one conditional GET.",
      ref: "design-decisions.md: D8",
      ok: ["B"],
      flows: [{ e: "sB", label: "304 Not Modified", rev: true }],
      set: { B: ["applied_seq = 41", "fresh: serve locally"] },
    },
    {
      title: "200: the index moved, catch up first",
      body: "A 200 response carries a newer index. Here last_seq is 43 while this node has applied 41, so it must apply entries 42 and 43 before it is allowed to answer.",
      ref: "protocol.md: Replica state, Catch-up",
      active: ["B", "store"],
      flows: [{ e: "sB", label: "200 last_seq = 43", rev: true }],
      set: { B: ["applied_seq = 41", "behind by 2"] },
    },
    {
      title: "Fetch and apply missing entries in order",
      body: "The node downloads each missing WAL entry and its pack, indexes the pack into the bare repo, then runs update-ref with the recorded old value as a check. Application is idempotent by sequence number.",
      ref: "design-decisions.md: D5; protocol.md: Replica state",
      active: ["B", "store"],
      flows: [{ e: "sB", label: "GET wal + packs 42,43", rev: true }],
      set: { B: ["apply seq 42", "apply seq 43", "applied_seq = 43"] },
    },
    {
      title: "Serve from the local repository",
      body: "upload-pack streams the pack to the client from local disk. The response reflects the state at last_seq of the index the node just verified.",
      ref: "architecture.md: Guarantees, reads are served only after freshness verification",
      ok: ["B", "client"],
      flows: [{ e: "gB", label: "pack", rev: true }, { e: "cg", label: "pack", rev: true }],
      set: { B: ["applied_seq = 43", "fresh: serve locally"] },
    },
    {
      title: "If the store is unreachable, fail closed",
      body: "Without a successful freshness check the node refuses the read by default. An opt-in stale read mode exists for operators; it is reported in metrics and response headers so it is never silent.",
      ref: "design-decisions.md: D8",
      fault: ["B"],
      flows: [{ e: "sB", label: "timeout", bad: true }, { e: "gB", label: "503", rev: true, bad: true }],
      set: { B: ["freshness unknown", "reject read"] },
    },
  ],
};

// ---------------------------------------------------------------- WAL publication
const walPublish: Scene = {
  id: "wal",
  title: "WAL publication",
  blurb: "Immutable objects first, one mutable pointer last.",
  w: 960,
  h: 480,
  nodes: [
    nd("w", 20, 170, 140, 100, "Writer node", "node", "primary"),
    nd("packs", 300, 20, 300, 100, "packs/<sha>.pack", "object", "write-once, content keyed"),
    nd("wal", 300, 150, 300, 100, "wal/<id>.wal", "object", "write-once, id keyed"),
    nd("index", 300, 280, 300, 170, "index.json", "mutable", "the only mutable key"),
    nd("reader", 740, 280, 190, 170, "Reader", "node", "any replica or rebuild"),
    nd("sweeper", 740, 20, 190, 230, "Sweeper", "actor", "deletes unreferenced objects"),
  ],
  edges: [
    { id: "wP", pts: [[160, 195], [210, 195], [210, 70], [300, 70]] },
    { id: "wW", pts: [[160, 220], [300, 200]] },
    { id: "wI", pts: [[160, 245], [210, 245], [210, 365], [300, 365]] },
    { id: "iR", pts: [[600, 365], [740, 365]] },
    { id: "swP", pts: [[740, 70], [600, 70]], dashed: true },
    { id: "swW", pts: [[740, 200], [600, 200]], dashed: true },
  ],
  steps: [
    {
      title: "Stage the pack",
      body: "The pack is written to a key derived from its content hash. Retries are idempotent. At this point no reader can discover it because nothing points at it.",
      ref: "protocol.md: Object store layout; design-decisions.md: D2",
      active: ["w", "packs"],
      flows: [{ e: "wP", label: "PUT" }],
      set: { packs: ["<sha>.pack  size, sha256", "invisible to readers"] },
    },
    {
      title: "Stage the WAL entry",
      body: "The entry names the pack and carries ref_updates and a checksum. It has no sequence number: position is assigned by the index at publication.",
      ref: "protocol.md: WAL entry",
      active: ["w", "wal"],
      flows: [{ e: "wW", label: "PUT" }],
      set: { wal: ["ref_updates, pack ref", "checksum (sha256)"] },
    },
    {
      title: "The index still shows the old log",
      body: "Readers consult index.json, which still ends at sequence 41. A crash at this point leaves two unreferenced objects: garbage, not corruption.",
      ref: "protocol.md: Publish algorithm, Recovery",
      active: ["index", "reader"],
      flows: [{ e: "iR", label: "last_seq 41" }],
      set: { index: ["last_seq: 41", "frontier: 30", "pointers: 1-30, 31..41", "etag: e41"] },
    },
    {
      title: "Publish with PutIf",
      body: "A single conditional write adds the entry pointer and assigns seq 42, together with the updated refs map. Either the whole thing happens or nothing does.",
      ref: "protocol.md: Index, Publish algorithm step 5",
      active: ["w"],
      ok: ["index"],
      flows: [{ e: "wI", label: "PutIf(e41)" }],
      set: { index: ["last_seq: 42", "entries: 31..42", "refs: updated", "etag: e42"] },
    },
    {
      title: "Readers now see sequence 42",
      body: "A replica doing a conditional GET gets the new index, then fetches the entry and the pack by the keys the index lists. Entries are applied in index order only.",
      ref: "protocol.md: Replica state",
      active: ["reader"],
      flows: [{ e: "iR", label: "last_seq 42" }],
    },
    {
      title: "Crash after publication, before the ack",
      body: "The push is durable and visible but the client never heard. It retries with the same id. The index lists the id in recent_ids (the last 256), so the retry returns success without re-applying. recent_ids survives compaction for exactly this case.",
      ref: "protocol.md: Index recent_ids; Recovery",
      fault: ["w"],
      set: { w: ["crashed before ack", "client retries same id"], index: ["last_seq: 42", "recent_ids: [..., <id>]", "retry: already published"] },
    },
    {
      title: "Garbage is swept later",
      body: "Objects that were uploaded but never published, from a crash before the CAS, are deleted by a sweeper after a grace period. Nothing the index still references is ever deleted.",
      ref: "design-decisions.md: D2, D9",
      active: ["sweeper"],
      flows: [{ e: "swP", label: "DELETE if unreferenced" }, { e: "swW", label: "DELETE if unreferenced" }],
    },
  ],
};

// ---------------------------------------------------------------- recovery
const recovery: Scene = {
  id: "recovery",
  title: "Recovery",
  blurb: "Any node can be deleted and rebuilt from the object store alone.",
  w: 960,
  h: 480,
  nodes: baseNodes({ B: { sub: "replica, rank 1", lines: ["bare repo (local)"] } }),
  edges: baseEdges,
  steps: [
    {
      title: "A node loses its disk",
      body: "node-b's local repositories are gone: a failed disk, a wipe fault, or a deliberate delete. Because the local copy is only a cache of the log, no acknowledged push is lost.",
      ref: "architecture.md: Guarantees, any node can be deleted and rebuilt",
      fault: ["B"],
      set: { B: ["local repos: deleted", "applied_seq: unknown"] },
    },
    {
      title: "Traffic routes around it",
      body: "The gateway sees a 503, or the coordinator stops seeing heartbeats, and moves down the rendezvous ranking to the next healthy node. Clients keep working.",
      ref: "architecture.md: Gateway; design-decisions.md: D10",
      active: ["gw", "A"],
      fault: ["B"],
      flows: [{ e: "gB", label: "503", bad: true, rev: true }, { e: "gA", label: "failover" }],
    },
    {
      title: "Read the index",
      body: "The restarted node, or one started with the rebuild action, fetches index.json. It lists the pointers that tile the log from 1 to last_seq, the compaction frontier and the authoritative refs.",
      ref: "architecture.md: Recovery; protocol.md: Index",
      active: ["B", "store"],
      flows: [{ e: "sB", label: "GET index.json", rev: false }],
      set: { B: ["index: last_seq 42", "frontier 30", "O(log n) pointers"] },
    },
    {
      title: "Apply the compaction pointers",
      body: "A compaction pointer covers a whole range, say 1 to 30, with one pack and an absolute ref state at its end. Restore therefore replays a logarithmic number of packs instead of one per push.",
      ref: "design-decisions.md: D15; protocol.md: Compaction",
      active: ["B", "store"],
      flows: [{ e: "sB", label: "GET pack for 1..30", rev: true }],
      set: { B: ["apply pointer 1..30", "applied_seq = 30"] },
    },
    {
      title: "Replay the remaining pointers in order",
      body: "Pointers 31 to 41 and the push at 42 are fetched and applied with the recorded old values as a check. Order is the index order, never anything else.",
      ref: "protocol.md: Ordering; design-decisions.md: D5",
      active: ["B", "store"],
      flows: [{ e: "sB", label: "GET wal 31..42 + packs", rev: true }],
      set: { B: ["apply 31 .. 42", "applied_seq = 42"] },
    },
    {
      title: "Verify, then serve",
      body: "Before serving, the node compares its local refs with index.refs. They must be equal. A mismatch means the node refuses to serve and reports the divergence instead of guessing.",
      ref: "architecture.md: Data flows, Recovery",
      ok: ["B"],
      set: { B: ["local refs == index.refs", "ready to serve"] },
    },
    {
      title: "Back in rotation",
      body: "The node answers reads again. The demo stack exposes this as POST /admin/rebuild/{repo}, which returns the number of entries replayed and the milliseconds taken.",
      ref: "admin-api.md: Node admin API, rebuild",
      ok: ["B", "client"],
      flows: [{ e: "gB", label: "pack", rev: true }, { e: "cg", label: "pack", rev: true }],
    },
  ],
};

export const baseScenes = { system, fetch: fetchScene, wal: walPublish, recovery };
