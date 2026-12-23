# S3 backend notes

Implementation: `internal/storage/s3.go` (minimal SigV4 client, path style, no SDK, design decision D12).

## Configuration

`DGIT_STORE=s3` plus `DGIT_S3_ENDPOINT`, `DGIT_S3_BUCKET` (default `halyard`), `DGIT_S3_REGION` (default `us-east-1`), `DGIT_S3_ACCESS_KEY`, `DGIT_S3_SECRET_KEY`. `storage.FromEnv("s3")` creates the bucket when missing, retrying for up to 30s so it tolerates a store that is still booting.

## Mapping

| Operation | Request | Result mapping |
|---|---|---|
| `PutIf(expected="")` | `PUT` with `If-None-Match: *` | 412 or 409 -> `ErrPreconditionFailed` |
| `PutIf(expected=v)` | `PUT` with `If-Match: "v"` | 412 or 409 -> `ErrPreconditionFailed`; 404 (key absent) -> `ErrPreconditionFailed` |
| `GetIfChanged` | `GET` with `If-None-Match: "have"` | 304 -> notModified |
| `Get` | `GET` | 404 -> `ErrNotFound` |
| `List` | ListObjectsV2, follows `NextContinuationToken` | sorted keys |
| `Delete` | `DELETE` | 404 treated as success (idempotent) |

Version is the ETag with quotes stripped. Network errors and 5xx become errors wrapping `ErrUnavailable`.

Retries: `Get`, `GetIfChanged`, `Put`, `Delete`, `List` retry up to 3 times with exponential backoff (50ms base) on network errors and 5xx. `PutIf` is never retried: a lost acknowledgement followed by a retry would turn a write that landed into a spurious precondition failure. The caller sees `ErrUnavailable` and must re-read, which is the behavior the index layer's lost-ack handling already expects.

## Observed behavior of a real MinIO

Server: MinIO `RELEASE.2026-12-21T00-09-29Z`. Docker Hub `minio/minio` is no longer pullable (pull access denied) and quay.io/ghcr.io refused anonymous pulls on this machine, so the tests ran against `cgr.dev/chainguard/minio:latest`, which is the same MinIO server. Raw requests (curl `--aws-sigv4`) returned:

| Request | Status |
|---|---|
| PUT new key, `If-None-Match: *` | 200 |
| PUT existing key, `If-None-Match: *` | 412 |
| PUT with `If-Match` current ETag | 200 |
| PUT with `If-Match` stale ETag | 412 |
| PUT with `If-Match` on a key that does not exist | 404 (not 412) |
| GET with `If-None-Match` equal to current ETag | 304 |
| GET with `If-None-Match` of a different ETag | 200 |

So MinIO honors every conditional header we rely on. The 404 for `If-Match` on a missing key is why the client maps 404 to `ErrPreconditionFailed` when `expected` is non-empty.

The CAS race tests (`TestS3CASRace`) passed against it: 16 concurrent create-if-absent calls gave exactly 1 success and 15 `ErrPreconditionFailed`; 16 concurrent updates from the same ETag gave exactly 1 success and 15 failures. Conformance, 1105-key paginated listing and awkward key characters (space, `+`, `&`, `=`) also passed.

## Caveats

- ETags of single-part uploads are the MD5 of the content. Rewriting identical bytes yields the same ETag, so a CAS cannot distinguish "unchanged" from "changed and changed back" (ABA). The index object must therefore contain a monotonic sequence number so consecutive versions always differ in content.
- Other S3-compatible stores may not implement `If-Match` or `If-None-Match` on PUT (older MinIO, some gateways silently ignore them, which would break CAS). The conformance and race tests will catch that, so run them (`DGIT_S3_ENDPOINT=... go test ./internal/storage`) before trusting a new backend.
- Request bodies are fully buffered and hashed for signing (no streaming, no multipart). Fine for packs up to hundreds of MB, not for multi-GB objects.
