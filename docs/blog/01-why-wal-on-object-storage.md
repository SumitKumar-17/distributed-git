# Why a write-ahead log on object storage

*Halyard research notes, part 1 of 7*

**Abstract.** Git's data model is easy to replicate badly and hard to replicate cheaply. We study one point in the design space: keep every repository's durable truth as an append-only log of immutable objects in an object store, publish each push with a single compare-and-swap (CAS) on one small index object, and treat every local repository as a disposable cache that can be rebuilt from that log. This post states the problem, contrasts the approach with synchronous replica fan-out, and separates what the public article "Git at any scale" says from what Halyard designed on its own. Later posts cover the publication protocol, replica freshness, and fault-injection testing.

**Thesis.** If the only mutable durable object per repository is one index, and every other durable object is immutable and content-addressed, then the hard part of distributed Git (agreeing on ref state) collapses into one CAS on one key, and replica management collapses into "verify against that key, then replay".

## 1. The problem

A Git repository is a Merkle DAG. Each commit names its parents and a tree, each tree names blobs and subtrees, and every name is a hash of the content. Two properties matter for storage design.

First, content addressing makes objects immutable and trivially cacheable, which suits an object store. Second, answering any real question (clone, fetch, merge-base, blame) means walking the DAG, and every step of the walk depends on the previous step. Stored naively as one object per key, a fetch becomes a chain of dependent round trips. Git's own answer is the packfile: objects bundled and delta compressed, with the bundle layout chosen for compression and not for graph locality. That works well on a local disk and badly across a network of small reads.

The second half of a push is easy to overlook. A push is two things: a pack of objects, and a reference transaction that moves one or more refs from an old value to a new value. Objects alone are inert, because a commit that no ref reaches is unreachable. So "durably accepting a push" decomposes into **persist the objects** (idempotent, order independent, can be done in parallel) and **move the refs** (the only step that needs agreement).

That decomposition is the entire lever. Everything below follows from taking it seriously.

## 2. Two ways to make Git highly available

### 2.1 Synchronous replica fan-out

The classic design keeps N full copies of each repository, each an ordinary Git repository on local disk, and keeps them consistent at write time. The public article describes its earlier system ("Spokes") this way; the notes in `docs/research-notes.md` record it as explicit [E] facts: packs are fanned out to all replicas in parallel without coordination, and the ref update runs a three-phase commit across replicas using Git reference transactions, needing a majority to acknowledge. Because all replicas are current, any replica can serve any read.

The costs the article lists are the ones you would predict from the protocol shape. Push latency is bounded by the slowest replica in the quorum path. The replica floor of three is too high for the long tail of tiny repositories. Repositories become "pets": you need a routing database, per-repository checksums and repair jobs. And if two of three copies are damaged, quorum is lost.

### 2.2 A log in object storage

The alternative moves durability out of the replicas and into a shared, already-replicated store. The article describes its newer system ("Continuity") with a write-ahead log in S3-compatible storage: one WAL entry per push or batch, a separate WAL index object, local bare repositories on NVMe for all Git operations, and an acknowledgement only after persistence. In this design replicas are caches. They hold no unique data, so their count can be anything from one to hundreds and they can be deleted at will.

The same decomposition from section 1 appears directly in the code. Here is the two-step push as implemented in `internal/refs/refs.go`:

```go
func (m *Manager) Commit(ctx context.Context, r Request) (*index.Result, error) {
	e, err := wal.Stage(ctx, m.Store, r.Repo, r.ID, m.Node, r.Pack, r.Updates)
	if err != nil {
		return nil, err
	}
	opt := m.Index
	opt.Node = m.Node
	return index.Publish(ctx, m.Store, e, opt)
}
```

`Stage` uploads immutable data. `Publish` is the single agreement step. Nothing else in the write path is allowed to make a push visible.

![Halyard architecture](../diagrams/architecture.svg)

*Figure 1. Nodes hold disposable bare repositories. The object store holds the truth, and only `index.json` is mutable.*

## 3. What the article states and what we designed ourselves

Honesty about provenance is a project rule (`AGENTS.md`, rule 2). `docs/research-notes.md` tags each claim from the article as explicit **[E]**, vague or diagram-only **[V]**, or not specified **[N]**. Halyard's own choices live in `docs/design-decisions.md`, each labelled as an independent design.

What the article states, in our paraphrase and per the notes:

- A WAL in S3-compatible storage, one entry per push or batch, a separate WAL index object, and compacted packs. The article's compaction figure (as read by us, tag [V] in the notes) shows geometrically sized packs, a frontier, and compacted packs taking the place of the entries they cover; Halyard's compaction follows that shape, with the details in decision D15 being ours.
- A push's packfile is written locally and uploaded in parallel, the WAL entry is a separate object, and uploading the entry does not publish it. (Halyard's `wal.Stage` uploads sequentially; parallelism is a possible optimization, not something we do.) Publication happens when the ref transaction is prepared and the index gets a pointer to the entry.
- Any node may act as primary, WAL updates use atomic compare-and-swap on S3, and the practical primary is first in rendezvous order.
- Replication is optimistic: a UDP packet after a push, then replicas pull from S3. Gossip is not required for correctness.
- Replicas remember the ETag of the last index they saw and use a conditional GET as the freshness check.

What the article does not specify (the [N] items), and which Halyard therefore had to invent:

| Question | Halyard's answer | Where |
|---|---|---|
| Index format | One JSON object per repository holding sequence, entry pointers that tile the sequence range, a compaction frontier, authoritative refs and recent ids | decisions D3 and D15, `internal/index` |
| How ref conflicts are resolved | Expected-old values checked against `index.refs` inside the CAS loop | D4 |
| WAL entry encoding | JSON with a sha256 checksum over the canonical header | `internal/wal/entry.go` |
| Gossip packet format | 18 byte header (magic `DG`, version, type, seq, three lengths) plus repo, node, etag | `internal/replication/gossip.go` |
| Behaviour when entry is uploaded but not indexed | Invisible until indexed | D2 |
| Corruption detection | Verify local refs and connectivity against the index; rebuild on mismatch | `internal/materializer` |

We make no claim that any of these match Cursor's implementation, and a reader should not infer that they do. The one place the article gives numbers (pushes per second on S3 Standard and S3 Express One Zone) is quoted in the notes as a reported measurement, and Halyard does not attempt to reproduce it. At the time of writing there is no `docs/benchmarks.md` in this repository, so this series contains no performance numbers of our own.

## 4. The invariants the design rests on

Let a repository's durable state be the object `index.json` with version token `V` (an ETag), plus a set `S` of immutable objects. We rely on these invariants, each enforced in code and tested.

**I1 (immutability).** Every key except `index.json` is written once, and its name is derived from content (`packs/<sha256>.pack`) or from an idempotency id (`wal/<id>.wal`). Re-uploading is therefore harmless. `TestStageIsIdempotent` stages the same push three times and asserts exactly one pack and one entry exist.

**I2 (visibility).** An object is part of repository state if and only if `index.json` references it. A staged entry that is never published has no effect on any reader. This is what makes "upload succeeded, publication failed" a non-event.

**I3 (linearization).** Changes to `index.json` are totally ordered by its version token, because the store's `PutIf` succeeds only against the current version. The sequence number of a publication is `last_seq + 1` of the index it was computed from, so sequence numbers are dense and gap-free.

**I4 (derived state).** Any local repository is a function of `index.json` and `S`: replaying the index's pointers in order yields refs equal to `index.refs`. A replica that disagrees is wrong by definition and is rebuilt, never reconciled.

I2 and I3 together give the safety property of the next post. I1 and I4 give the recovery story of post 3. Proof sketches are in those posts, where the relevant code is.

![Object store key layout](../diagrams/key-layout.svg)

*Figure 2. Only `index.json` is ever overwritten; every other key is write-once.*

The store contract that I3 depends on is deliberately tiny (`internal/storage/store.go`):

```go
// PutIf writes only if the current version equals expected (empty means
// absent). Returns ErrPreconditionFailed otherwise.
PutIf(ctx context.Context, key string, data []byte, expected Version) (Version, error)
```

Memory and filesystem backends implement it and pass one shared conformance suite (`TestMemoryConformance`, `TestFSConformance`). The filesystem backend serializes CAS with an `flock`. A minimal SigV4 S3 client (`internal/storage/s3.go`) maps `PutIf` onto `If-Match` and `If-None-Match: *`. Whether a given S3 compatible service honours those headers exactly is an assumption we test rather than assume: `docs/s3-notes.md` records raw requests against one MinIO build and a CAS race test (`TestS3CASRace`) that requires exactly one winner among 16 concurrent writers. We did not re-run those here, and the notes warn that some other S3 compatible stores silently ignore the headers, which would break the design.

## 5. Related work

*This section is general background and is not a claim about the article's internals.*

**Synchronous replication of Git.** The Spokes style described above is the closest relative. Its virtue is that every replica is a full, current Git repository. Its cost is coordination on the write path and operational weight per repository. Halyard trades the former for a log read on the read path (a conditional GET) and moves the operational weight into the object store.

**A DHT of Git objects.** The article reports that an earlier object-per-key store on JGit handled normal operations but made clone too slow, because the wire protocol needs packfiles and a DHT has no cheap way to produce one. Halyard avoids the problem by never storing loose objects remotely: the unit stored is the pack from the push, and reads run `git upload-pack` against a real local repository.

**Consensus protocols.** Raft and Paxos solve the general problem of agreeing on a replicated log among failure-prone peers, and a Raft group per repository would also give linearizable pushes. They would also bring leader election, membership change, and a write path that needs a quorum of live peers. Halyard instead delegates agreement to a single atomic primitive that an external store already provides. It does not implement consensus; it relies on the store's CAS being linearizable. That is a smaller proof obligation and a larger trust assumption.

**Conditional writes on object stores.** S3 and several S3 compatible systems offer conditional `PutObject` (`If-None-Match`, `If-Match`). This is what makes the one-key CAS design possible without an external lock service (decision D1 rejects etcd for exactly this reason). Systems such as log-structured and lakehouse table formats use the same trick of publishing a small manifest atomically over immutable data files, and Halyard's index plays that role for Git.

## 6. Limitations

Stated plainly, as the roadmap's "Known gaps" section requires:

- **Per-repository write throughput is bounded by CAS round trips.** All pushes to one repository funnel through one key. Group commit (decision D6, `internal/refs` and `index.PublishBatch`) coalesces concurrent pushes to one repository into one CAS when their ref updates do not conflict, and unit tests show fewer CAS calls. We have no clean measurement of the benefit yet: the benchmark runs so far are exploratory and were taken on a loaded machine, so we quote none.
- **The index grows until compaction runs.** `internal/compaction` merges a suffix of adjacent pointers into one compaction pointer whenever the oldest pointer of that suffix is small against the bytes after it (post 5), so a full restore replays a bounded number of pointers, and `Collect` deletes unreferenced objects after a retention window of at least 15 minutes (post 6). The pointer bound is proved for any push size distribution and measured on synthetic sizes, but we have no restore-time benchmark on a real repository.
- **Staging garbage waits for the retention window.** `Collect` removes entries that the index does not reference (for example the loser of a CAS race) and their packs once they are older than the retention, and removes orphan packs, which a client that died between its pack and entry upload leaves behind, by the stamp in their own key. A retry after a lost acknowledgement leaves one extra attempt of garbage.
- **Trust in the store.** Linearizability of pushes is exactly as strong as the store's conditional write. A store with eventually consistent conditional writes would break I3.
- **Read availability depends on the store.** A replica serves reads only after a successful freshness check, so an object store outage fails reads closed. The opt-in stale-read mode in decision D8 is not implemented.
- **A 304 proves currency, not disk integrity.** A replica that gets a 304 cross-checks only that its recorded refs and objects still exist on disk (a stat-level check added after the chaos findings in post 7); it does not re-verify every file (see post 3).
- **Security is minimal.** Static bearer tokens with roles, request limits at the gateway, no TLS (see `docs/security.md`).
- **Verification is bounded.** The protocol is model checked only at small bounds (post 6) and the randomized harness is smoke sized (post 7).

Next: [post 2](02-atomic-publication-with-cas.md) shows why the publication step yields exactly one winner.
