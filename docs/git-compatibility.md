# Git client compatibility

Halyard serves Git smart HTTP by orchestrating the upstream `git` binary
(`upload-pack`, `index-pack`, `update-ref`); it does not implement the pack or
negotiation logic itself. Compatibility is therefore mostly inherited from
Git, and the interesting surface is the thin layer we own: request framing,
the receive-pack command parser, freshness checks and the single publication
point in the WAL index.

The matrix below is executable. Every row is a test in `tests/compat` that
drives a real `git` client (tested with git 2.56.1) against in-process nodes,
both directly and through the gateway. Rows marked "baseline" also run against
a plain `git http-backend` served over CGI, which validates that the test
expectations match upstream Git rather than our assumptions.

Run it with `go test -p 2 ./tests/compat`. The 200 MB case is opt-in:
`DGIT_COMPAT_LARGE=1 go test -p 1 ./tests/compat -run Large -v`.

## Matrix

Status: **ok** works as in stock Git, **ok (note)** works with a documented
difference, **unsupported** fails by design.

| Feature | Status | Test | Notes |
|---|---|---|---|
| clone, fetch, push | ok | `TestCloneFetchPushPullRebase` | also baseline |
| `pull --rebase` | ok | `TestCloneFetchPushPullRebase` | reads via a second node see the first node's push (freshness check) |
| `ls-remote` | ok | `TestLsRemote` | peeled tags (`^{}`), `--heads`; also baseline |
| shallow clone `--depth`, `--deepen`, `--unshallow` | ok | `TestShallowCloneDeepenAndPush` | also baseline |
| `--shallow-since` | ok | `TestShallowSince` | |
| push from a shallow clone | ok (note) | `TestShallowCloneDeepenAndPush` | the client's `shallow` lines are parsed and ignored; the objects the pack lacks already exist on the server, so connectivity holds |
| partial clone `--filter=blob:none` | ok | `TestPartialCloneBlobNone` | works under protocol v0 and v2 because the served `upload-pack` is run with `uploadpack.allowFilter=true`. Lazy blob fetch on checkout works (v2). Without that flag git prints "filtering not recognized by server" and silently clones everything |
| lightweight and annotated tags | ok | `TestTagsLightweightAnnotatedAndPushTags` | also baseline |
| `push --tags`, tag delete, `fetch --prune --prune-tags` | ok | same | |
| branch delete | ok | `TestBranchDelete` | deleting a missing ref fails, as in Git |
| force push, `--force-with-lease`, non-fast-forward | ok (note) | `TestForcePushAndNonFastForwardRejected`, `TestForcePushWithStaleLeaseRejected`, `TestServerRejectsStaleOldValue` | A plain non-fast-forward push is refused by the *client*. The server default matches stock Git (`receive.denyNonFastForwards=false`): a forced update with a correct old value is accepted. An update whose old value is stale is refused by the server (ref CAS), which is what serialises racing pushers |
| `push --atomic` | ok | `TestAtomicPush` | every push is already one WAL entry published by a single index CAS, so a rejected ref rejects the whole command list |
| push options (`-o`) | ok (note) | `TestPushOptions` | advertised (`receive.advertisePushOptions=true`), parsed, logged and **ignored**: no hooks run on a node |
| multiple refs per push | ok | `TestAtomicPush` | |
| 50 MB random binary | ok | `TestLargeBinaryPush50MB` | see "Large files" |
| 200 MB sparse-ish file | ok (opt-in) | `TestLargeSparse200MB` | `DGIT_COMPAT_LARGE=1`; see "Large files" |
| 2000 small files in one commit | ok | `TestManySmallFiles` | |
| long ref names (2 KB, deep, non-ASCII) | ok | `TestLongRefNames` | limited by the filesystem (255 bytes per component) |
| 2000 refs | ok | `TestTwoThousandRefs` | v0 and v2 `ls-remote` and `--mirror` clone; 2000-ref clone request is gzipped by the client |
| submodule-bearing repo | ok (note) | `TestSubmoduleGitlink` | the gitlink (mode 160000) is stored and round-trips. Halyard hosts the superproject only; the submodule is a separate repository the client fetches itself |
| symbolic HEAD | ok (note) | `TestSymbolicHEAD` | `HEAD` is advertised as `symref=HEAD:refs/heads/main` and is fixed to `refs/heads/main` for every repository. There is no way to change it. A repository whose only branch is `trunk` clones with "remote HEAD refers to nonexistent ref" and no checkout (the branch itself works) |
| clone of an empty repository | ok | `TestEmptyRepoCloneWarns` | "You appear to have cloned an empty repository"; first push works; also baseline |
| concurrent clones (8, mixed nodes) | ok | `TestConcurrentClones` | |
| `git archive --remote` | unsupported | `TestArchiveRemoteUnsupported` | `git-upload-archive` is not served (HTTP 404). Smart HTTP has no archive service in stock Git either; this is an ssh/git-protocol feature |
| dumb HTTP | unsupported | n/a | `info/refs` without `?service=` returns 403 |
| protocol v0 | ok | `TestProtocolVersions` | also baseline |
| protocol v1 | ok | `TestProtocolVersions` | `version 1` line is emitted by git for upload-pack |
| protocol v2 (upload-pack) | ok | `TestProtocolVersions`, `TestProtocolV2RawAdvertisementShape`, `TestProtocolV2PerRequestFreshness` | see "Protocol v2" |
| protocol v2 (receive-pack) | n/a | `TestProtocolV2RawAdvertisementShape` | does not exist in Git; clients push over v0 even with `protocol.version=2` |
| gzip request bodies | ok | `TestGzipRequestBodies` | fetch (git gzips large requests) and a hand-made gzip receive-pack POST |
| chunked uploads (`http.postBuffer`) | ok | `TestChunkedPushViaPostBuffer` | `Transfer-Encoding: chunked` through node and gateway. The baseline CGI cannot do this at all (it answers "Chunked request bodies are not supported by CGI") |
| bare `0000` receive-pack probe | ok | `TestEmptyReceivePackProbe` | see bugs below |
| sideband progress | ok | `TestSidebandProgress` | server `remote: Enumerating objects ...` lines arrive on band 2 under v0 and v2; also baseline |
| oversize push | ok (note) | `TestPushLimitReturns413` | `MaxPushBytes` is enforced with HTTP 413 (from `Content-Length` before reading, or while streaming); no ref is left behind |

## Protocol v2

The client sends `Git-Protocol: version=2` on `info/refs` and on every POST.
The node sanitizes the header value (letters, digits and `=:-_.,` only) and
passes it to `git upload-pack --stateless-rpc` as `GIT_PROTOCOL`, for the
advertisement and for each POST, exactly as `git-http-backend` does.

- The v2 advertisement is the capability list (`ls-refs`, `fetch`,
  `object-format`); it carries no refs and no `# service=` preamble.
- `ls-refs` and `fetch` are separate POSTs. Each one runs `Fresh` (the index
  check, with catch-up if the node is behind) before `upload-pack` is started.
  `TestProtocolV2PerRequestFreshness` pushes through node 1, then clones with v2
  through node 2, which has never seen the repository, and asserts that node 2
  synced on more than one request and that a later `ls-remote` sees a newer push.
- v0 is unchanged and remains the fallback for clients that send no header.
- `receive-pack` ignores the header (v2 does not exist for pushes).

## Large files

Measured by `TestLargeBinaryPush50MB` (and the opt-in 200 MB test) on a
4-core machine that was shared with other jobs at load average above 10, so
the timings are indicative only and vary by a factor of two between runs. The
cluster uses the in-memory object store, so about one copy of every pack
pushed stays on the Go heap by construction; a real object store would not
have that. "Heap" is the peak `HeapInuse` of the single test process, which
contains the nodes, the gateway and the store; "RSS" is the whole process.
Memory of the child `git` processes is **not** included.

| Case | Target | Time | Peak Go heap | Notes |
|---|---|---|---|---|
| push 50 MB random | node | 6 to 11 s | 100 to 200 MB | 2 to 4x the pack |
| push 50 MB random | gateway | 7 s | about 200 to 265 MB | the gateway buffers the body again to be able to fail over |
| push 50 MB random | git http-backend | 8 s | about 50 MB (CGI body buffer) | needs `http.postBuffer` above the pack size |
| clone 50 MB random | node / gateway | 3 to 5 s / 2 s | about 100 / 150 MB | includes the store's copy |
| push 200 MB sparse-ish | node / gateway | 4 s / 7 s | 4 to 52 MB | the file compresses to a tiny pack, so this exercises large objects in `index-pack`, not the HTTP path |

The honest summary: a node holds a pushed pack in memory more than once (the
request buffer, then the re-read of the completed pack that is handed to the
WAL writer), and the gateway holds it once more. The receive-pack handler
now parses the command list from the stream and reads the pack exactly once,
preallocated from `Content-Length`, instead of buffering the body and copying
the pack out of it. Streaming the pack straight into `git index-pack --stdin`
needs `Node.Push` and `refs.Commit` to take a reader instead of `[]byte`
(`internal/node/node.go`, outside the surgical-edit scope of this work), and
`refs.Commit` needs the whole pack for the object-store upload anyway, so a
node's memory is still proportional to the largest push. `MaxPushBytes`
(default 1 GiB) bounds it.

## Bugs found and fixed

1. **Every push larger than `http.postBuffer` (1 MB by default) failed.** The
   client then switches to chunked encoding and first sends a 4-byte `0000`
   probe POST; the node answered 400 and the client aborted ("unexpected
   disconnect while reading sideband packet"). The probe now gets 200.
2. **Protocol v2 was ignored.** The `Git-Protocol` header was dropped and the
   client silently fell back to v0. Upload-pack now speaks v0, v1 and v2 (see above).
3. **Push options were refused** ("the receiving end does not support push
   options"). They are now advertised and, since there are no hooks, ignored.
4. **Pushing from a shallow clone was rejected** (`shallow <sha>` lines were
   parsed as commands). They are now consumed.
5. **Partial clone silently downloaded everything** because `uploadpack.allowFilter`
   was off.
6. **Oversize pushes returned 400.** They now return 413, and a declared
   `Content-Length` above the limit is refused before reading the body.
7. **The request body was copied twice** (buffer, then the pack sliced out of
   it); now once.

## Limitations

- `HEAD` is always `refs/heads/main`; it cannot follow a repository's real default branch.
- Push memory is proportional to the pack (see above); the gateway buffers whole request bodies and does not enforce a push limit of its own.
- `report-status-v2` is accepted, but replied to in `report-status` form. The two differ only for refs rewritten by `proc-receive` hooks, which do not exist here.
- Push options are accepted and ignored. No server-side hooks.
- No authentication or authorization; no ssh or `git://` transport; no dumb HTTP; no `git archive --remote`.
- All refs in the bare repository are advertised; Halyard has no private ref namespace to hide. Ref names are those Git itself accepts and the filesystem can hold.
- Partial clone is served by git's own filter support; objects are not stored separately by size, so a `blob:none` clone saves transfer but not node work.
- The 200 MB test uses a highly compressible file; it does not measure wire-heavy transfer at that size.
