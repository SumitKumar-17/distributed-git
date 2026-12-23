# Research notes: "Git at any scale"

Source: https://cursor.com/blog/git-at-any-scale (Aug 18, 2026, Vicent Martí, 27 min read). The full text and every figure were read in a browser, including the interactive diagrams and the SVG charts (section 9). Tags: **[E]** explicitly stated, **[V]** vague, implied or shown only in a diagram, **[N]** not specified (we must design it). Summaries are in our own words.

## 1. Problem framing

- [E] Git objects are content addressed but form a DAG, so traversal needs many dependent lookups. A naive object-per-key store is slow.
- [E] Earlier approaches: a DHT object store on JGit (normal ops fine, clone too slow because the wire protocol needs packfiles), NFS (slow, buggy), block replication (GFS, DRBD: hard to operate, slow).
- [E] Why filesystem distribution hurts: packfile layout is unrelated to DAG layout and objects are delta compressed, so one operation turns into random reads over gigabytes. Caching whole repos per node does not scale to hundreds of thousands of repos.

## 2. Spokes (the older architecture)

- [E] Operates at packfile level; every replica is an ordinary Git repo on local NVMe; replicas stay synchronously consistent.
- [E] A push has two parts: packfile (objects) and a reference transaction. Commits are unreachable until a ref points at them.
- [E] Packfile fan-out to all replicas in parallel, uncoordinated. Ref update runs three-phase commit across replicas using Git reference transactions (lock ref, verify old value, hold until commit or abort). Majority ack needed.
- [E] Any replica can serve reads because all are current.
- [E] Pain points: push latency bounded by slowest replica; replica floor (3) too high for many tiny repos; repos are pets so you need a routing DB, per-repo checksums, repair jobs; quorum loss if 2 of 3 copies corrupt.

## 3. Continuity (the newer architecture)

- [E] Primitive: a WAL in S3-compatible storage. One WAL entry per push (or batch), a separate WAL index object, compacted packs.
- [E] Local bare repo on NVMe is used for all Git operations with upstream tooling.
- [E] Push path: packfile written locally and uploaded to S3 in parallel. WAL entry is a separate object; uploading it does not publish it. Publication happens when the ref transaction is prepared on the local repo and the WAL index gets a pointer to the entry. Ack only after persistence. Pushes are linearized. Batching avoids one PUT per push.
- [V] WAL entry encoding (file names hint at a protobuf manifest) and index internals are not described.
- [E] Rendezvous hashing maps repo id to ranked nodes. No routing DB; routing state is repo id plus healthy node set.
- [E] Any node may act as primary; WAL updates use atomic compare-and-swap on S3. Practical primary is first in rendezvous order; other nodes pay more CAS retries.
- [V] Conflict flow in diagram: upload race, conflict, refetch, rebase, retry. Policy not given.

## 4. Replication

- [E] Optimistic: after a push a UDP gossip packet carries metadata; replicas then pull from S3. Loss, misrouting, topology change are tolerated; gossip is not required for correctness.
- [E] Replica stores the ETag of the last index it saw. Reads do a conditional GET: 304 means fresh (under 10 ms average claimed), 200 returns new index to catch up before serving.
- [E] Replica count unbounded (hundreds for hot repos, one for tiny repos). Idle repos are evicted locally and rematerialized from WAL.
- [N] Gossip membership, fanout, authentication, packet format, lag bounds.

## 5. Compaction

- [E] Needed because full restore replays all entries, and because Git lookups slow as pack count grows. Only the primary compacts; result is written to local repo and to the WAL; replicas download compacted packs (bandwidth instead of CPU).
- [V] "Compaction frontier" in a diagram marks compacted entries.
- [N] Triggers, geometric policy parameters, frontier storage, race handling with in-flight pushes.

## 6. Recovery and consistency

- [E] Restore replays WAL; missing repo on any host is materialized on demand. WAL keeps provenance so replicas can be rewound or fast-forwarded.
- [E] Pushes are linearizable and persisted before ack. Reads verified against S3 so all reads are consistent.
- [N] Corruption detection mechanism, parallel replay, behavior during S3 outage, interplay between 304 check and an entry uploaded but not yet indexed (our design: not visible until indexed).

## 7. Reported measurements

- [E] Spokes simulator default: 5 replicas, 20 ms one way latency. Synthetic tests to 100 replicas: linear read scaling, no push regression.
- [E] S3 Standard: about 120 pushes/s sustained while compacting and replicating. S3 Express One Zone: above 300 pushes/s, limited by on-disk compaction speed.
- [N] Hardware, repo sizes, percentile latencies, workload. We make no claim to reproduce these numbers; our benchmarks will state their own hardware and workloads.

## 8. What this means for our project

We reproduce the architecture shape: WAL objects, a CAS-published index, ETag-conditional freshness checks, UDP gossip as a hint, primary-only compaction, rendezvous placement. Everything marked [N] is an independent design in `design-decisions.md`.

## 9. Figures, interactive diagrams and charts (read directly from the page)

Sections of the article, in order: What's hard about Git?, Git without packfiles, GitHub and filesystems, Spokes and Consistency, Continuity (subsections Consensus, Replication, Compaction, Scale, WAL as truth), Origin.

### 9.1 Figures

1. **DAG walk (interactive).** A commit/tree/blob graph next to a key/value store, with counters "objects 0/54" and "round trips". Illustrates that each pointer is unknown until the previous object is fetched, so an object-level KV store costs one round trip per hop.
2. **Packfile hexdump** (`pack-7d9a.pack`, header `PACK` version 2, 0x36 = 54 objects) next to a commit graph. Illustrates that pack layout has no relation to DAG layout.
3. **3PC quorum animation.** Coordinator and five participants, one offline, phases 1 voting, 2 pre-commit, 3 do-commit, quorum shown as 4/5, a "restore all" control.
4. **Spokes simulator.** Sliders: playback speed (default 0.010x), replicas (default 5), one-way latency (default 20 ms). Stages UPLOAD, PREPARE, LOCK, COMMIT, with the coordinator "needing 5/5 acks". The caption says to raise replicas and latency to see commit throughput fall.
5. **Push flow (step-through).** Steps PUSH, INDEX, UPLOAD, GET, LOCK, PUT, REF TXN. Actors: git client, the node ("walgit", receiving, with a local bare repo), S3 with `.wal` objects and the index object `gitwal.pb` that carries an etag and lists `#N -> <hash>.wal`. Reading of the order: receive pack, fetch index, upload pack and `.wal`, GET index, LOCK the ref in the local repo (prepare the reference transaction), PUT the index conditionally, then commit the reference transaction.
6. **CAS conflict (step-through).** Two nodes A and B, both at index `#41 4b1e.wal` (etag e0). Each uploads its pack and its own `#42` entry (`9f4d` vs `b7e3`). Both issue `PUT If-Match e0`. Steps UPLOAD, RACE, CONFLICT, REFETCH, REBASE, RETRY, DONE. The loser refetches the index and its entry takes the next position.
7. **Replication (step-through).** Primary, replica, S3 and a fetching client. Steps PUSH, COMMIT, GOSSIP, REPLICATE, FETCH, GET 304, SERVE, with a checkbox "Drop the UDP gossip datagram" (when dropped, the replica's conditional GET returns 200 with the new index and it catches up before serving).
8. **Fleet figure.** One S3 bar on top, eight nodes below, each holding a few colored repository tiles with small activity dots, i.e. repositories are a warm cache on whichever nodes want them. Goes with the idle-repository garbage collection text.
9. **Compaction figure.** Left: local packs of geometrically decreasing size, a vertical "compaction frontier", new packs arriving to the right of it. Right: S3 index listing entries such as `#12 6db3.wal`, `#40 be0e.wal`, then `#97 0ec8.wal`, `#98 f61e.wal`, `#99 8f28.wal`, ... with a counter of packs. Reading [V]: compacted packs take the place of the range of entries they cover, and the log is a short list of geometrically sized packs, so compaction is incremental, not a full rewrite.
10. **Two throughput charts** for `everysphere`, Cursor's monorepo, x axis number of replicas (3, 10, 25, 50, 75), series S3 Standard and S3 Express One Zone. The caption says all pushes are linearizable and persisted before acknowledgement and all clones are fully consistent.

### 9.2 Chart values (read from the SVG geometry, so approximate, within about 1 percent of axis range)

Clones per minute: Standard about 10.8k, 35k, 93k, 181k, 277k at 3, 10, 25, 50, 75 replicas. Express about 11.7k, 39k, 92k, 183k, 295k. Both are close to linear, about 3.6k to 3.9k clones per minute per replica.

Pushes per minute (y axis to 24k): Standard about 5.5k, 5.5k, 5.5k, 5.3k, 5.4k. Express about 17.5k, 18.1k, 18.4k, 18.1k, 18.0k. Push throughput is flat in the number of replicas. The text says "up to 120/s" for Standard (7.2k per minute) and "more than 300/s" for Express (18k per minute); the Express plateau matches, the Standard chart sits lower than the text maximum.

### 9.3 Things the first summary missed

- The "WAL as truth" argument: Azure DevOps already stores packfiles as blobs but keeps references in a relational database (SQL Server); the authors prefer a design with no external database because Git data consistency matters most. Provenance: every push and every repack is in the WAL, so any past state can be inspected, replicas can be rewound and fast-forwarded, and a Git bug can be pinpointed and reverted.
- Spokes mechanics: packfiles fan out to all replicas with no coordination, only the reference transaction goes through 3PC, using Git's own ability to prepare a reference transaction (lock, verify old value, hold until commit or abort).
- The Scale argument that replication and compaction are linked: more pushes means more packs to compact, and in Spokes compaction has to run on every replica, where simultaneous maintenance on two nodes can cause a failover.
- Continuity prepares the reference transaction on the local repo as part of the push (steps LOCK, PUT, REF TXN). Our implementation validates old values against refs stored in the index instead (design decision D4); see `design-decisions.md` D14 for the planned article-faithful variant.
- Compaction in the article is incremental and geometric and lands in the WAL; ours initially rewrote a full snapshot each time (design D9). See D15.
- The article reports no latency percentiles, hardware or repo sizes; our benchmarks do not try to reproduce its numbers.
