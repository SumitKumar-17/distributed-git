# Research notes: "Git at any scale"

Source: https://cursor.com/blog/git-at-any-scale. Tags: **[E]** explicitly stated, **[V]** vague, implied or shown only in a diagram, **[N]** not specified (we must design it). Summaries are in our own words.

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
