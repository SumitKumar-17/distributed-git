# Atomic publication with compare-and-swap

*Halyard research notes, part 2 of 7*

**Abstract.** A push in Halyard is made durable in two steps. It first stages immutable objects that nobody can see, then publishes them with one compare-and-swap (CAS) on the repository's index object. We state the safety and idempotency properties this gives, sketch why they hold, and point to the code and tests that exercise them. The headline property is that if several pushes expect the same old value of a ref, at most one of them is published, and under an uncontended store exactly one is.

**Thesis.** Agreement on ref state does not need a consensus implementation in the repository layer. It needs a store that offers a linearizable single-key CAS, an index that carries the authoritative refs, and a publish loop that re-validates its expectations on every retry.

## 1. Stage, then publish

![Push flow](../diagrams/push-flow.svg)

*Figure 1. The two phases of a push. Everything above the CAS is invisible to readers.*

The step labels borrow the vocabulary of the article's step-through push figure (as recorded in `docs/research-notes.md`, section 9): PUSH, UPLOAD, GET, PUT. The article's figure also has LOCK and REF TXN steps, in which the node prepares a Git reference transaction on its local repository before the conditional PUT and commits it afterwards. Halyard does that now (decision D14, `node.Push` and `node.prepare`): the node prepares the local transaction before it stages, keeps the lock across the CAS, and commits or aborts afterwards. The CAS remains the linearization point, so the safety argument below does not depend on the local lock; the lock serializes same-node pushes through Git's ref locks. Early versions validated against `index.refs` only and applied refs after publication. The diagram draws those two steps as planned.

**Stage** (`internal/wal/stage.go`) uploads two kinds of immutable object, each under a key that is unique to this staging attempt:

```go
e := &Entry{Repo: repo, ID: id, Kind: KindPush, Node: node, CreatedAt: time.Now().UTC(), RefUpdates: updates}
if len(pack) > 0 {
	h := sha256.Sum256(pack)
	sha := hex.EncodeToString(h[:])
	e.Pack = &PackRef{Key: PackKey(repo, sha), SHA256: sha, Size: int64(len(pack))}
	if _, err := st.Put(ctx, e.Pack.Key, pack); err != nil {
		return nil, err
	}
}
```

The pack key is `repos/<repo>/packs/<sha256>.<ms>-<nonce>.pack` and the entry key is `repos/<repo>/wal/<id>.<ms>-<nonce>.wal`, where `id` is the idempotency key and `<ms>-<nonce>` is the attempt stamp (Unix milliseconds plus 4 random bytes). A retry of the same push therefore writes new keys and never rewrites an old one; post 6 explains why that matters for garbage collection. The code above is the earlier form with content hash and id keys; the current `wal.Stage` uses `AttemptPackKey` and `AttemptEntryKey` and sets `CreatedAt` from the attempt stamp, which starts the publish deadline. The entry carries the ref updates as `(ref, old, new)` triples and a sha256 checksum over its canonical encoding. Staging assigns no sequence number; that is deliberate, because the position of an entry in the log is not known until publication.

**Publish** (`internal/index/index.go`) is the only operation that changes what readers can see. The index is one JSON object per repository:

```go
type Index struct {
	Version int    `json:"version"`
	Repo    string `json:"repo"`
	LastSeq uint64 `json:"last_seq"`
	// Frontier is the highest sequence covered by a compaction pointer.
	Frontier  uint64            `json:"frontier"`
	Entries   []Pointer         `json:"entries"`
	Refs      map[string]string `json:"refs"`
	RecentIDs []string          `json:"recent_ids"`
	UpdatedAt time.Time         `json:"updated_at"`
	UpdatedBy string            `json:"updated_by"`
}
```

`Entries` is a list of pointers, each naming one WAL entry. A push pointer covers exactly its `Seq`; a compaction pointer covers a range `[From, Seq]` (post 5). The pointers tile `[1, LastSeq]` without gaps, and publication always appends a push pointer at `LastSeq + 1`. `Refs` is the authoritative ref state as of `LastSeq`. Because the index carries it, validating a push's expected old values needs no log replay: it needs one read.

## 2. The publish loop

The core of `Publish`, abridged to the lines that matter:

```go
cur, ver, err := Load(ctx, st, e.Repo)
...
if seq, dup := cur.hasID(e.ID); dup {
	return &Result{Seq: seq, Duplicate: true, Attempts: attempt, Index: cur, Version: ver}, nil
}
if err := cur.CheckRefs(e.RefUpdates); err != nil {
	return nil, err
}
next := cur.clone()
next.LastSeq++
ptr := Pointer{Seq: next.LastSeq, ID: e.ID, Key: wal.EntryKey(e.Repo, e.ID), Kind: string(e.Kind)}
if e.Pack != nil {
	ptr.Size = e.Pack.Size
}
next.Entries = append(next.Entries, ptr)
...
nv, err := st.PutIf(ctx, key, b, ver)
if err == nil {
	return &Result{Seq: next.LastSeq, Attempts: attempt, Index: next, Version: nv}, nil
}
if !errors.Is(err, storage.ErrPreconditionFailed) && !retryable(err) {
	return nil, err
}
```

and the validation function:

```go
func (ix *Index) CheckRefs(updates []wal.RefUpdate) error {
	for _, u := range updates {
		cur := ix.Refs[u.Ref]
		if wal.IsZero(cur) && wal.IsZero(u.Old) {
			continue
		}
		if cur != u.Old {
			return &RefConflict{Ref: u.Ref, Want: u.Old, Have: cur}
		}
	}
	return nil
}
```

Each iteration reads the index and its version `ver`, validates, builds the successor, and tries to install it only if the version is still `ver`. A precondition failure means someone else published first, so the loop starts over with a fresh read, re-running `CheckRefs` against the new state. Retries use bounded, jittered exponential backoff (default 64 attempts). A store error that is retryable (`ErrUnavailable`, `ErrInjected`) is retried the same way, and exhaustion returns `ErrTooManyRetries`.

**Two changes since this excerpt was written.** The pointer key is `e.StoredKey()`, the attempt key chosen at staging, not `wal.EntryKey(repo, id)`. And each iteration also enforces the publish deadline: an entry whose `CreatedAt` is older than `MaxStageAge` (5 minutes by default) is refused with `ErrStageExpired` before the CAS is sent, and the caller stages it again as a new attempt. The deadline does not affect the safety argument below; it exists so that garbage collection can be sound (post 6). Concurrent pushes to one repository are also coalesced by `PublishBatch` (group commit, decision D6), which applies the same checks per entry and publishes the non-conflicting ones with one CAS.

## 3. Safety: no lost updates, and one winner per race

**Assumptions.**
(a) `PutIf(key, data, V)` is atomic: it succeeds iff the current version of `key` is `V`, and successful writes are totally ordered.
(b) Version tokens do not repeat across successive states of the index (no ABA on the index object).
(c) `Load` returns some committed state of the index together with its version.

Assumption (b) holds because every successful publication increments `last_seq` and so produces different bytes. The in-memory store derives the version from a content hash (`versionOf`), and S3 ETags behave similarly for distinct content, so a version token identifies one index state.

Let the successive index states be `I0, I1, I2, ...`, where `Ik` is installed by the `k`th successful publication `Pk`.

**Claim S1 (no lost update).** For every `k` and every update `(r, old, new)` in `Pk`, `I(k-1).Refs[r] == old` (treating absent and zero as equal). Equivalently, the history of each ref is a chain in which every update names the value it replaced.

*Proof sketch.* `Pk` succeeded, so its `PutIf` carried a version `V` and by (a) the current version was `V` at that instant. By (b) and (c), `V` identifies exactly one state, and the code passes to `PutIf` the version returned by the same `Load` whose result it passed to `CheckRefs`. So `CheckRefs` ran on a state with version `V`, and that state is the one `Pk` replaced, namely `I(k-1)`. `CheckRefs` returned nil, which is the statement of the claim. ∎

**Corollary S2 (one winner per race).** Let `P` and `P'` both read the same state `I` and conflict, meaning both expect `old = A` for ref `r` and install different values. At most one of them succeeds, because both issue `PutIf` with `I`'s version and by (a) and (b) only one such write can succeed. The loser's retry reads a state in which `r` already holds the winner's value, so `CheckRefs` fails and it returns `*RefConflict`, unless `r` has since returned to `A`.

The "unless" is real: if a third publication moved `r` back to `A`, a late `P'` truthfully passes, because its precondition held in the state it validated. This is ordinary compare-and-set semantics, and Git's `update-ref` with an old value behaves the same way. In the race test below the new values are distinct and nothing moves the ref back, so exactly one winner is expected.

**What this does not claim.** It does not say the winner is "best". Updates to different refs commute and both succeed (section 4). Local repositories are derived state (post 3).

![Two pushes, one winner](../diagrams/cas-race.svg)

*Figure 2. The CAS race, labelled with the article's UPLOAD, RACE, CONFLICT, REFETCH, REBASE, RETRY, DONE where Halyard does the same thing. Push 2's conditional PUT fails, it refetches, and `CheckRefs` rejects it. If it had touched a different ref, its REBASE is simply building the next index from the fresh read (no pack is rewritten), then RETRY and DONE.*

### The test that exercises S1

`TestSameBranchRaceExactlyOneWins` in `internal/index/index_test.go` seeds `main = A`, then launches eight goroutines that each publish a different new value with `old = A`, for 50 rounds:

```go
_, errs[i] = Publish(ctx, st, entry(fmt.Sprint("c", i), up("refs/heads/main", "A", fmt.Sprint("N", i))), Options{})
...
if wins != 1 {
	t.Fatalf("round %d: want exactly 1 winner, got %d", round, wins)
}
```

Every error that is not a `*RefConflict` fails the test, so the seven losers must lose by conflict and not by timeout or some other error. This checks the "exactly one" direction (liveness under an in-memory store) as well as "at most one" (safety). It runs against the in-memory store, whose `PutIf` takes a mutex, so it validates the publish loop's logic against assumption (a) and does not validate any particular network store. The test is also a statistical check, not a proof: 400 racing publishes is evidence, and the argument above is the reason we expect it to hold.

## 4. Liveness and disjoint refs

Non-conflicting pushes must not block each other. `TestDisjointRefsAllSucceedWithDenseSeq` launches 24 goroutines, each creating its own branch. All 24 succeed, and the test then asserts the log has no gaps:

```go
for i, p := range idx.Entries {
	if p.Seq != uint64(i+1) {
		t.Fatalf("gap at %d: %d", i, p.Seq)
	}
}
```

Compaction is a second kind of writer on the same key. It changes `Entries` and `Frontier` but never `Refs` or `LastSeq`, so a push that loses a CAS to a compaction retries, passes `CheckRefs` again, and appends. Conversely, a compaction that loses to a push re-plans. Post 5 gives the argument. A CAS loser whose refs are untouched simply retries on the new base. Its `CheckRefs` still passes, it appends at `last_seq + 1`, and the order of arrival becomes the order in the log. A contender can in principle starve past the 64 attempt budget; batching (decision D6) is the intended remedy and is **not implemented**.

## 5. Failure atomicity: why the middle of a push is safe

Consider a crash or failure at each point of `refs.Manager.Commit`:

| Failure point | State after | Reader-visible effect |
|---|---|---|
| Pack `Put` fails | Nothing durable or a stray pack | None |
| Entry `Put` fails | Pack, no entry | None |
| Between stage and publish | Pack and entry staged | None; unreachable garbage |
| `PutIf` fails before landing | Same as above | None |
| `PutIf` lands, response lost | Entry published | Visible, but the caller saw an error |

The first four rows follow from I2 (visibility). The fifth is the interesting one.

## 6. Lost acknowledgements and idempotency

The S3 client is built with this case in mind: per `docs/s3-notes.md`, `PutIf` is never retried by the client, because a retry after a lost acknowledgement would turn a write that landed into a spurious precondition failure. The caller sees `ErrUnavailable` and must re-read, which is exactly what the publish loop's next `Load` does.

The store can apply a write and then fail to tell us. The fault-injecting store models it directly: a `Rule` with `After: true` runs the operation and then returns the error. `TestDuplicateAfterLostAck` uses it:

```go
// The CAS lands but the caller sees an error: the classic lost ack.
f.AddRule(storage.Rule{Op: "putif", After: true, Times: 1})
e := entry("p1", up("refs/heads/main", wal.ZeroSHA, "A"))
r, err := Publish(ctx, f, e, Options{})
...
if !r.Duplicate {
	t.Fatal("retry should detect that the entry was already published")
}
idx, _, _ := Load(ctx, mem, "o/r")
if idx.LastSeq != 1 {
	t.Fatalf("entry applied twice: last_seq=%d", idx.LastSeq)
}
```

**Claim S3 (idempotent publication).** For a fixed entry id, any number of `Publish` calls, including retries after ambiguous failures, results in at most one log entry.

*Sketch.* Entry ids are written into `Entries[].ID` at the same CAS that creates the entry, and the loop checks `hasID` on every fresh read before building a successor. If an earlier attempt's `PutIf` landed, every later read observes the id and returns `Duplicate`. If it did not land, the id is absent and the retry proceeds normally. The two cases are mutually exclusive by (a), so there is no interleaving that publishes twice. After compaction merges pointers, the original push ids no longer appear in `Entries` (a merged pointer carries the compaction entry's id), so `RecentIDs` (the last 256 published ids) keeps the check alive. In that case `Duplicate` is reported with sequence 0, because the original sequence is no longer a pointer of its own. A retry that arrives after more than 256 later publications can no longer be recognized by id, which bounds the idempotency window. ∎

One caveat about what is tested and where the layers differ follows.

**Code and docs diverge at the node layer.** `docs/protocol.md` says a client retries "with the same `id`". But `node.Push` generates a fresh id per call (`newID()` returns `push-<random hex>`), and a Git client has no way to supply one. So a Git client that retries a push after a lost response creates a *new* entry id, and `Publish` cannot match it by id. What saves the situation is a different, weaker check in `node.Push`:

```go
func alreadyApplied(rc *index.RefConflict, cmds []git.Command) bool {
	for _, c := range cmds {
		if c.Ref == rc.Ref {
			return rc.Have == c.New
		}
	}
	return false
}
```

If the retry's `CheckRefs` fails because the ref already holds the very value the push wanted, the node treats the push as already applied and acknowledges it. This is correct for the common case, but it is a heuristic over ref values and not an id match: it inspects only the first command that matches the conflicting ref, and it cannot distinguish "my earlier attempt landed" from "someone else pushed the identical commit". Both outcomes leave the repository in the state the client asked for, so we consider the acknowledgement acceptable, but the sequence number is not reported (`Seq` is 0). There is no automated test of this path yet. The index-level idempotency (S3) is tested; the node-level retry is reasoned about, not tested, and the planned fault-injection suite is the place for it (post 4).

## 7. What the safety rests on

A leader-based replicated log would give the same linearizable order (post 1 explains why we avoid it). The price of delegating to the store is that safety rests entirely on assumption (a), and (b) is also store-dependent: `docs/s3-notes.md` points out that single-part S3 ETags are an MD5 of the content, so a CAS cannot tell "unchanged" from "changed and changed back". The monotonic `last_seq` guarantees consecutive index versions differ.

## 8. Limitations

- **Safety is relative to the store's CAS.** The argument above is conditional on (a). The filesystem backend serializes CAS with a lock file. The S3 backend's own notes (`docs/s3-notes.md`) report that `TestS3CASRace` gave exactly one winner among 16 concurrent writers against a real MinIO and that older or other S3 compatible stores may ignore the conditional headers, so a new backend must pass that test before it is trusted.
- **No batching, finite retry budget.** One CAS per push bounds per-repository throughput, and under extreme contention `ErrTooManyRetries` is a real outcome.
- **Garbage.** Losers and crashed pushes leave staged objects. `compaction.Collect` removes unreferenced entries (and their packs) older than a retention window of at least 15 minutes, and orphan packs by their own key stamp; post 6 covers the race this once had.
- **Ref semantics.** `CheckRefs` treats the absent ref and the zero id as equal, which matches Git, but only exact-value checks are supported, with no ref-name locking beyond the value.

Previous: [post 1](01-why-wal-on-object-storage.md). Next: [post 3](03-replicas-gossip-and-freshness.md).
