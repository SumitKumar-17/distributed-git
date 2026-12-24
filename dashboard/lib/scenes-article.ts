import { STORE_LINES, baseScenes, nd, type DEdge, type DNode, type Flow, type Scene, type Step } from "./scenes";

// Figures that follow the step vocabulary of the public article, mapped onto our protocol.
// Anything attributed to the article is limited to what docs/research-notes.md section 9 records.
// Entry ids are symbolic (<id-A>, <id-B>) on purpose.

// ---------------------------------------------------------------- push
const push: Scene = {
  id: "push",
  title: "Halyard push flow",
  blurb: "PUSH, INDEX, UPLOAD, GET, LOCK, PUT, REF TXN.",
  w: 960,
  h: 480,
  nodes: [
    nd("client", 20, 190, 110, 80, "Git client", "client", "smart HTTP"),
    nd("gw", 210, 190, 130, 80, "Gateway", "gateway", "stateless"),
    nd("A", 430, 120, 170, 230, "node (primary)", "node", "local bare repo", ["idle"]),
    nd("store", 730, 30, 210, 420, "Object store", "store", "S3 / MinIO / filesystem", STORE_LINES),
  ],
  edges: [
    { id: "cg", pts: [[130, 230], [210, 230]] },
    { id: "gA", pts: [[340, 230], [430, 230]] },
    { id: "sA", pts: [[600, 170], [730, 170]] },
    { id: "sA2", pts: [[600, 300], [730, 300]] },
  ],
  steps: [
    {
      title: "PUSH",
      body: "The client pushes through the gateway. The primary runs git receive-pack into a quarantine, which gives it the new pack. No reference has moved yet, so the new commits are unreachable and invisible.",
      ref: "architecture.md: Data flows, Push",
      active: ["client", "gw", "A"],
      flows: [{ e: "cg", label: "git push" }, { e: "gA", label: "receive" }],
      set: { A: ["pack in quarantine", "no ref has moved"] },
    },
    {
      title: "INDEX",
      body: "The node reads the repository's index object together with its ETag. The ETag identifies exactly which version of the log this push is built on. The index also holds refs at last_seq, so old values can be validated without replaying anything.",
      ref: "protocol.md: Publish algorithm step 3; Index",
      active: ["A", "store"],
      flows: [{ e: "sA", label: "GET index.json", rev: true }],
      set: { A: ["index last_seq = 41", "etag = e41"] },
    },
    {
      title: "UPLOAD",
      body: "The pack and the WAL entry are uploaded under write-once attempt keys that carry a timestamp and a nonce, so no key is ever rewritten (D16). The entry's creation time starts a publish deadline. Uploading the entry does not publish it. The entry has no sequence number yet and nothing points at it.",
      ref: "protocol.md: Publish algorithm steps 1 and 2; design-decisions.md: D2, D16",
      active: ["A", "store"],
      flows: [{ e: "sA", label: "PUT packs/<sha>" }, { e: "sA2", label: "PUT wal/<id>.wal" }],
      set: { store: [STORE_LINES[0], "wal/<id>.wal  (staged)", "packs/<sha>.pack  (staged)", STORE_LINES[3]] },
    },
    {
      title: "GET",
      body: "Before publishing, the node asks for the index again with its stored ETag. If nothing changed it still holds the right version. If something changed, the CAS conflict path begins (see the conflict figure).",
      ref: "protocol.md: Publish algorithm steps 3 to 5",
      active: ["A", "store"],
      flows: [{ e: "sA", label: "GET index If-None-Match e41", rev: true }],
      set: { A: ["index unchanged", "etag = e41"] },
    },
    {
      title: "LOCK",
      body: "The article prepares a reference transaction on the local repository here: lock each ref and verify its old value, then hold. Halyard does the same with git update-ref --stdin (start, prepare): same-node pushes serialize through git's own ref locks. The index CAS then validates old values against index.refs (D4), which is what makes the push linearizable across nodes.",
      ref: "design-decisions.md: D4, D14",
      active: ["A"],
      set: { A: ["prepare ref txn", "update-ref --stdin prepare", "locks refs, verifies old values"] },
    },
    {
      title: "PUT",
      body: "The conditional write: PutIf(index.json, new index, If-Match e41). The new index lists the entry at seq 42 and carries the updated refs. This single object write is the linearization point. If it succeeds the push is durable and ordered. When several pushes to the same repository are in flight on one node, a group commit loop publishes the ones that do not conflict as one batch with one CAS (D6).",
      ref: "protocol.md: Publish algorithm steps 4 and 5; design-decisions.md: D1, D6",
      active: ["A"],
      ok: ["store"],
      flows: [{ e: "sA", label: "PutIf If-Match e41" }],
      set: { store: ["index.json  last_seq 42", "entries += wal/<id>", "packs/<sha>.pack", STORE_LINES[3]] },
    },
    {
      title: "REF TXN",
      body: "With the index published the node commits the prepared reference transaction (D14) and acknowledges the client. The ack only follows persistence. Replicas learn of seq 42 by gossip, shown in the replication figure.",
      ref: "protocol.md: Publish algorithm step 6; design-decisions.md: D14",
      ok: ["client", "A"],
      flows: [{ e: "gA", label: "ok", rev: true }, { e: "cg", label: "ok", rev: true }],
      set: { A: ["ref txn committed", "applied_seq = 42"] },
    },
  ],
};

// ---------------------------------------------------------------- CAS conflict
const cas: Scene = {
  id: "cas",
  title: "CAS conflict",
  blurb: "UPLOAD, RACE, CONFLICT, REFETCH, REBASE, RETRY, DONE.",
  w: 960,
  h: 480,
  nodes: [
    nd("A", 30, 40, 200, 120, "node A", "node", "writer", ["built on #41, e0"]),
    nd("B", 30, 320, 200, 120, "node B", "node", "writer", ["built on #41, e0"]),
    nd("idx", 520, 140, 410, 200, "index.json", "mutable", "one object per repo", ["last_seq: 41", "etag: e0", "#41 <prev>.wal"]),
  ],
  edges: [
    { id: "ai", pts: [[230, 100], [380, 100], [380, 220], [520, 220]] },
    { id: "bi", pts: [[230, 380], [380, 380], [380, 280], [520, 280]] },
  ],
  steps: [
    {
      title: "UPLOAD",
      body: "Two writers hold the same view of the log: index at #41, ETag e0. Each uploads its own pack and its own WAL entry for the next position, entry <id-A> and entry <id-B>. These uploads never collide because every attempt writes its own keys.",
      ref: "protocol.md: Publish algorithm steps 1 and 2",
      active: ["A", "B"],
      flows: [{ e: "ai", label: "PUT pack, wal/<id-A>" }, { e: "bi", label: "PUT pack, wal/<id-B>" }],
      set: { A: ["entry <id-A> staged", "built on #41, e0"], B: ["entry <id-B> staged", "built on #41, e0"] },
    },
    {
      title: "RACE",
      body: "Both writers publish at once with a conditional write that names the ETag they read: PUT If-Match e0. The object store orders the two requests; exactly one can match e0.",
      ref: "design-decisions.md: D1 Object store contract",
      active: ["A", "B", "idx"],
      flows: [{ e: "ai", label: "PUT If-Match e0" }, { e: "bi", label: "PUT If-Match e0" }],
    },
    {
      title: "CONFLICT",
      body: "A's write is applied first. The index becomes #42 <id-A> with ETag e1. B's write still names e0, so the store rejects it with a precondition failure (HTTP 412 on S3). Nothing of B's was published.",
      ref: "protocol.md: Publish algorithm step 5",
      active: ["A"],
      ok: ["idx"],
      fault: ["B"],
      flows: [{ e: "ai", label: "200 OK, etag e1" , rev: true }, { e: "bi", label: "412 Precondition Failed", rev: true, bad: true }],
      set: { idx: ["last_seq: 42", "etag: e1", "#42 <id-A>.wal"] },
    },
    {
      title: "REFETCH",
      body: "B re-reads the index. It now lists #42 <id-A> and carries ETag e1. B's uploaded pack and entry are still valid because they are immutable objects keyed by content and id.",
      ref: "design-decisions.md: D4",
      active: ["B", "idx"],
      flows: [{ e: "bi", label: "GET index.json", rev: true }],
      set: { B: ["index now #42, e1", "<id-B> still staged"] },
    },
    {
      title: "REBASE",
      body: "B's entry moves to the next position, #43, and B re-validates each ref update's old value against the refs of the new index. If A changed the same ref B was updating, the old value no longer matches and B's push is rejected here with a non-fast-forward style error. If the refs are disjoint, B proceeds.",
      ref: "design-decisions.md: D4 Reference state lives in the WAL",
      active: ["B"],
      set: { B: ["<id-B> becomes #43", "old values re-checked: ok"] },
    },
    {
      title: "RETRY",
      body: "B repeats the conditional write, now naming e1. Retries are bounded, with jittered backoff, so contention degrades to a short queue instead of livelock.",
      ref: "protocol.md: Publish algorithm step 5",
      active: ["B", "idx"],
      flows: [{ e: "bi", label: "PUT If-Match e1" }],
    },
    {
      title: "DONE",
      body: "The index lists both entries in order, #42 from A and #43 from B, and carries ETag e2. Both pushes are durable and linearized by the position the index gave them.",
      ref: "architecture.md: Guarantees",
      ok: ["A", "B", "idx"],
      flows: [{ e: "bi", label: "200 OK, etag e2", rev: true }],
      set: { idx: ["last_seq: 43", "etag: e2", "#42 <id-A>.wal", "#43 <id-B>.wal"], B: ["pushed as #43", "acked"], A: ["pushed as #42", "acked"] },
    },
  ],
};

// ---------------------------------------------------------------- replication
function replication(drop: boolean): Scene {
  const nodes: DNode[] = [
    nd("pc", 20, 40, 150, 80, "Pusher", "client", "git client"),
    nd("P", 270, 40, 190, 120, "Primary", "node", "local bare repo", ["applied_seq = 41"]),
    nd("R", 270, 320, 190, 120, "Replica", "node", "local bare repo", ["applied_seq = 41", "etag = e0"]),
    nd("fc", 20, 360, 150, 80, "Fetching client", "client", "git client"),
    nd("S", 640, 140, 300, 200, "Object store", "store", "index + WAL", ["index.json  #41, e0", "wal/", "packs/"]),
  ];
  const edges: DEdge[] = [
    { id: "pcP", pts: [[170, 80], [270, 80]] },
    { id: "PS", pts: [[460, 100], [550, 100], [550, 200], [640, 200]] },
    { id: "gos", pts: [[365, 160], [365, 320]], dashed: true },
    { id: "RS", pts: [[460, 380], [550, 380], [550, 280], [640, 280]] },
    { id: "fcR", pts: [[170, 400], [270, 400]] },
  ];
  const gossipOk: Flow[] = [{ e: "gos", label: "UDP hint seq=42" }];
  const steps: Step[] = [
    {
      title: "PUSH",
      body: "A client pushes to the primary. The pack and WAL entry are uploaded to the object store, as in the push figure.",
      ref: "architecture.md: Data flows, Push",
      active: ["pc", "P", "S"],
      flows: [{ e: "pcP", label: "git push" }, { e: "PS", label: "PUT pack, wal" }],
    },
    {
      title: "COMMIT",
      body: "The primary publishes by conditional write on the index and the push is acknowledged. The log is at #42 with ETag e1. The replica still holds #41 and has no reason to know.",
      ref: "protocol.md: Publish algorithm steps 5 and 6",
      active: ["P"],
      ok: ["S"],
      flows: [{ e: "PS", label: "PUT If-Match e0" }, { e: "pcP", label: "ok", rev: true }],
      set: { S: ["index.json  #42, e1", "wal/", "packs/"], P: ["applied_seq = 42"] },
    },
    drop
      ? {
          title: "GOSSIP",
          body: "The primary sends a UDP datagram with repo, seq and ETag to the replica. This one is dropped on the network. Nothing notices, because the datagram carries no guarantee and the design does not need one.",
          ref: "protocol.md: Gossip datagram; design-decisions.md: D7",
          active: ["P"],
          fault: ["R"],
          flows: [{ e: "gos", label: "dropped", bad: true }],
        }
      : {
          title: "GOSSIP",
          body: "The primary sends a small UDP datagram naming the repo, the new seq and the ETag. The replica treats it as an untrusted hint: it dedupes by (repo, seq), then acts on it.",
          ref: "protocol.md: Gossip datagram; design-decisions.md: D7",
          active: ["P", "R"],
          flows: gossipOk,
        },
  ];
  if (!drop) {
    steps.push(
      {
        title: "REPLICATE",
        body: "Triggered by the hint, the replica pulls entry #42 and its pack from the object store, applies them in order and records applied_seq = 42 with the new ETag. This happens in the background, before any reader asks.",
        ref: "design-decisions.md: D5; protocol.md: Replica state",
        active: ["R", "S"],
        flows: [{ e: "RS", label: "GET wal #42 + pack", rev: true }],
        set: { R: ["applied_seq = 42", "etag = e1"] },
      },
      {
        title: "FETCH",
        body: "Later, a client fetches from the replica. Reads can be served by any replica, so the gateway may route there.",
        ref: "architecture.md: Data flows, Fetch",
        active: ["fc", "R"],
        flows: [{ e: "fcR", label: "git fetch" }],
      },
      {
        title: "GET 304",
        body: "The replica verifies freshness with a conditional GET of the index using the ETag of the last index it applied. The store answers 304 Not Modified, so the local copy is current.",
        ref: "design-decisions.md: D8 Freshness before reads",
        active: ["R", "S"],
        flows: [{ e: "RS", label: "GET If-None-Match e1" }, { e: "RS", label: "304 Not Modified", rev: true }],
      },
    );
  } else {
    steps.push(
      {
        title: "FETCH",
        body: "A client fetches from the replica, which still believes it is at #41. It is about to be asked for data it has not got, and it does not know that yet.",
        ref: "architecture.md: Data flows, Fetch",
        active: ["fc", "R"],
        flows: [{ e: "fcR", label: "git fetch" }],
      },
      {
        title: "GET 200",
        body: "The mandatory freshness check is a conditional GET with ETag e0. The store answers 200 with a newer index (#42, e1) instead of 304. The replica knows it is behind and may not serve yet.",
        ref: "design-decisions.md: D8",
        active: ["R", "S"],
        flows: [{ e: "RS", label: "GET If-None-Match e0" }, { e: "RS", label: "200 OK, index #42, e1", rev: true }],
        set: { R: ["applied_seq = 41", "index says 42: behind"] },
      },
      {
        title: "REPLICATE",
        body: "The replica catches up before answering: it downloads entry #42 and its pack, applies them and records the new ETag. The lost datagram cost this read extra latency and nothing else.",
        ref: "design-decisions.md: D5; architecture.md: Guarantees",
        active: ["R", "S"],
        flows: [{ e: "RS", label: "GET wal #42 + pack", rev: true }],
        set: { R: ["applied_seq = 42", "etag = e1"] },
      },
    );
  }
  steps.push({
    title: "SERVE",
    body: drop
      ? "Now the replica runs upload-pack locally and streams the result. The read is consistent with the index even though gossip failed. Anti-entropy polling would have caught up eventually; the read path just made it immediate."
      : "The replica runs upload-pack against its local bare repo and streams the pack to the client. This is the common path: one small conditional request, then local disk.",
    ref: "architecture.md: Guarantees, reads are served only after freshness verification",
    ok: ["R", "fc"],
    flows: [{ e: "fcR", label: "pack", rev: true }],
  });
  return {
    id: drop ? "replication-drop" : "replication",
    title: "Replication",
    blurb: "PUSH, COMMIT, GOSSIP, REPLICATE, FETCH, GET 304, SERVE.",
    w: 960,
    h: 480,
    nodes,
    edges,
    steps,
  };
}

// ---------------------------------------------------------------- three phase commit
function threePC(offline: boolean): Scene {
  const ys = [20, 112, 204, 296, 388];
  const parts: DNode[] = ys.map((y, i) =>
    nd(`p${i + 1}`, 600, y, 220, 72, `Replica ${i + 1}`, "node", i === 4 && offline ? "offline" : "online", [i === 4 && offline ? "no response" : "bare repo, ref lock free"]),
  );
  const edges: DEdge[] = ys.map((y, i) => ({ id: `c${i + 1}`, pts: [[200, 240], [400, 240], [400, y + 36], [600, y + 36]] as [number, number][] }));
  const reach = offline ? 4 : 5;
  const toAll = (label: string): Flow[] => ys.map((_, i) => ({ e: `c${i + 1}`, label: i === 0 ? label : undefined }));
  const replies = (label: string): Flow[] =>
    ys.map((_, i) => (offline && i === 4 ? { e: `c${i + 1}`, label: "no reply", rev: true, bad: true } : { e: `c${i + 1}`, label: i === 0 ? label : undefined, rev: true }));
  const faultSet = offline ? ["p5"] : undefined;
  return {
    id: offline ? "3pc-offline" : "3pc",
    title: "Three-phase commit",
    blurb: "Spokes agrees on a reference update across replicas.",
    w: 960,
    h: 480,
    nodes: [nd("coord", 30, 170, 170, 140, "Coordinator", "gateway", "reference transaction", ["quorum needed: 3 of 5", "acks: 0"]), ...parts],
    edges,
    steps: [
      {
        title: "Packfiles already fanned out",
        body: "In Spokes the pack reaches every replica in parallel with no coordination. Only the reference update needs agreement, and each replica can prepare a reference transaction with Git itself: lock the ref, verify the old value, hold until told to commit or abort.",
        ref: "research-notes.md: 9.3 Spokes mechanics",
        active: ["coord", "p1", "p2", "p3", "p4", "p5"],
        fault: faultSet,
      },
      {
        title: "Phase 1: voting",
        body: offline
          ? "The coordinator asks every replica to prepare. Four reply yes and hold their ref lock. Replica 5 is offline and says nothing, so the coordinator has 4 of 5."
          : "The coordinator asks every replica to prepare: lock the ref and verify the old value. All five reply yes and hold their lock.",
        ref: "research-notes.md: 9.1 figure 3",
        active: ["coord"],
        fault: faultSet,
        flows: [...toAll("prepare?"), ...replies("yes")],
        set: { coord: ["quorum needed: 3 of 5", `votes: ${reach}/5`] },
      },
      {
        title: "Phase 2: pre-commit",
        body: `The coordinator records that a majority voted yes and tells every replica to pre-commit. ${offline ? "Four acknowledge." : "All five acknowledge."} A majority is enough to proceed; one unreachable replica does not block the push.`,
        ref: "research-notes.md: 2. Spokes",
        active: ["coord"],
        fault: faultSet,
        flows: [...toAll("pre-commit"), ...replies("ack")],
        set: { coord: ["quorum needed: 3 of 5", `pre-commit acks: ${reach}/5`] },
      },
      {
        title: "Phase 3: do-commit",
        body: `The coordinator tells everyone to commit. Each replica commits its reference transaction and releases the lock. The push is acknowledged to the client once a majority has committed.`,
        ref: "research-notes.md: 2. Spokes",
        ok: ["coord", "p1", "p2", "p3", "p4", ...(offline ? [] : ["p5"])],
        fault: faultSet,
        flows: [...toAll("do-commit"), ...replies("committed")],
        set: { coord: ["committed", `commit acks: ${reach}/5`] },
      },
      {
        title: offline ? "The offline replica must be repaired" : "Every replica agrees",
        body: offline
          ? "Replica 5 missed the decision. When it returns it must learn the outcome and repair, which is the operational cost of keeping many full replicas synchronously consistent. Use the toggle to restore all replicas and compare."
          : "All replicas hold the same state at the same moment. Any replica can serve reads, which is the property Spokes buys with this protocol. Use the toggle to take replica 5 offline.",
        ref: "research-notes.md: 2. Spokes pain points",
        ok: offline ? ["coord"] : ["coord", "p1", "p2", "p3", "p4", "p5"],
        fault: faultSet,
      },
    ],
  };
}

const system = baseScenes.system;
const fetchScene = baseScenes.fetch;
const wal = baseScenes.wal;
const recovery = baseScenes.recovery;
const replication0 = replication(false);
const replication1 = replication(true);
const threePC0 = threePC(false);
const threePC1 = threePC(true);

export const allScenes: Scene[] = [system, push, fetchScene, wal, cas, replication0, replication1, threePC0, threePC1, recovery];
export const sceneById = (id: string): Scene => {
  const s = allScenes.find((x) => x.id === id);
  if (!s) throw new Error(`unknown scene ${id}`);
  return s;
};
