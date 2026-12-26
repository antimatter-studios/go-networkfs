# Writing a driver

A driver is a Go package that implements [`pkg/api.Driver`](../pkg/api/driver.go)
and registers itself in the global driver registry. Downstream consumers
then use the driver either directly (Go import), through the per-driver
C-ABI wrapper (`lib<name>.a`), or through the combined dispatcher
(`libnetworkfs.a`, see [`cmd/networkfs/main.go`](../cmd/networkfs/main.go))
generated for Swift / Objective-C / other language consumers.

The tree currently ships eight drivers: FTP, SFTP, SMB, Dropbox, WebDAV,
Google Drive, S3, and OneDrive. FTP, SFTP, and WebDAV are good working
references for self-hosted servers; Dropbox, Google Drive, and OneDrive
show how to handle OAuth-refreshable tokens; S3 is the reference for
object-store semantics. Stick to the same shape and the CI and combined
dispatcher light up automatically.

## File layout

```
<name>/
  <name>.go            package <name>: driver impl + New + DriverTypeID
  <name>_test.go       unit + integration tests
  cmd/<name>/          package main: generated cgo wrapper -> lib<name>.a
```

Nothing exotic lives anywhere else. If you need helpers, put them in
unexported functions in `<name>.go`; if they're substantial enough to
deserve their own file, drop it in the same directory.

## What the package must expose

1. **`const DriverTypeID = N`** — a unique integer in the shared range
   documented in [ROADMAP.md](ROADMAP.md). Current assignments: FTP=1,
   SFTP=2, SMB=3, Dropbox=4, WebDAV=5, GDrive=6, S3=7, OneDrive=8.

2. **`func New() api.Driver`** — returns a fresh, unconnected driver.

3. **`init()`** — registers the factory:

   ```go
   func init() {
       api.RegisterDriver(DriverTypeID, New)
   }
   ```

4. **Unexported struct** implementing [`api.Driver`](../pkg/api/driver.go).
   The struct holds all mount state. Name it lowercase (e.g.
   `ftpDriver`) — consumers never touch it directly, so it stays out of
   the public surface.

## Interface contract

Read [`pkg/api/driver.go`](../pkg/api/driver.go) for the authoritative
signatures. Practical notes beyond the types:

- **Paths** are "/-rooted logical paths like `/foo/bar.txt`. The driver
  is responsible for joining them to the mount's `root` config before
  sending them upstream.
- **`Mount(config)`** is the only place to read config. Missing
  required keys return `&api.DriverError{Code: 1x, Message: "..."}`.
  Don't panic on bad input.
- **`Stat` and `ListDir`** must correctly classify files vs. directories
  (FTP's old List-probe fallback was a bug — see
  [ROADMAP.md §1](ROADMAP.md#1-fix-stat-misclassifying-files-as-directories--s)).
- **`CreateFile`** should stream. If the underlying protocol needs a
  known content length up front, use `io.Pipe` with a goroutine that
  runs the upload, same pattern as [ftp/ftp.go's `CreateFile`](../ftp/ftp.go).
  Buffering the whole payload in RAM is *not* acceptable.
- **`OpenFile`** returns an `io.ReadCloser` — stream the response, don't
  `ReadAll` it into memory.
- **`Remove`** deletes files or empty directories. Don't recurse.
- **Error mapping**: surface the sentinels from
  [`pkg/api/driver.go`](../pkg/api/driver.go) where recognisable
  (`ErrNotFound`, `ErrPermissionDenied`, etc.). Unknown errors pass
  through unwrapped — callers shouldn't have to know your underlying
  library's error types to distinguish kinds.
- **Revisions and conditional mutations** are optional. A driver whose
  server can enforce a precondition fills `FileInfo.Revision` with the
  server's opaque revision and implements `api.ConditionalDriver`
  ([`pkg/api/conditional.go`](../pkg/api/conditional.go)). The condition
  must be checked by the server while it applies the change: a `Stat`
  followed by an unconditional write is not an implementation, and a
  driver that cannot do better does not implement the interface, so the
  dispatcher refuses the operation with `ErrConditionNotSupported`
  instead. A refused precondition returns `api.ErrPreconditionFailed`
  (wrapped is fine; callers use `errors.Is`) and changes nothing. A
  driver that can report the revision a conditional write created returns
  an `api.RevisionWriter` from `CreateFileIfMatch`; it reports that
  revision only when nothing another client did can have produced it (a
  `Stat` after the write can), and `""` otherwise. WebDAV is the only
  driver that implements it today. Callers compare revisions with
  `api.SameRevision`, which weakly compares entity tags and compares
  anything else exactly, so a driver whose revisions are not entity tags
  must report one string per state.

## Logging

A driver logs through `internal/oplog`, never through `log`, `slog`'s default
logger or standard error. `Mount` calls `oplog.New(ctx, name)`, which takes the
logger `api.WithLogger` attached, and keeps the result with the mount. Use:

- `Time` (or `TimeListing`) in every exported operation, for slow ones;
- `Reconnect` around making a lost connection again;
- `Retry` before a request is sent again, or `RetryTransport` below a client
  library that retries by itself;
- `TokenRefresh` after asking for an access token.

These take an operation's name, a status or an error, and log an error only as
one of a fixed set of reasons. Do not add one that logs free text: errors and
servers' answers can repeat credentials and paths.

## Observing operations

A driver reports its operations to the mount's `api.Observer` through
`internal/observe`. It holds an `observe.Slot`, and every exported method that
takes a path goes through it:

- `Slot.Mount` and `Slot.Unmount` for those two;
- `observe.Await` or `AwaitErr` in place of `api.Await` or `api.AwaitErr`;
- `observe.Open` and `observe.Create` for open files, whose reads and writes
  are then observed too;
- `observe.List` for `ListDirFunc`, and `observe.Do` and `observe.DoCreate`
  for a method without a context.

Exported methods do not call one another, or one call would be observed twice.
`streamtest.Observer` fails for an exported method it does not check.

## Security defaults

Drivers that transport user data are all covered by the same rule:
never accept an unknown trust relationship silently.

- **TLS**: verify certs against system roots by default. Accepting
  self-signed certs requires an explicit opt-in config key (e.g.
  `ftps_insecure=true`). See [ftp/ftp.go's `tlsConfig`](../ftp/ftp.go).
- **SSH host keys**: require a `known_hosts` file or an explicit
  `insecure_host_key=true` — never default-accept any key. See
  [sftp/sftp.go's `buildHostKeyCallback`](../sftp/sftp.go).
- **Credentials**: read them from the config map given to `Mount`. A host
  that uses `api.Secret` calls `api.MountWithSecrets`, which adds the secrets
  to a copy of the map and clears it when `Mount` returns, so a driver needs
  no code for them. Do not keep the map, and never put a credential in an
  error or a log line
  ([ROADMAP.md §16](ROADMAP.md#16-credential-storage-abstraction--m--done)).

## Testing

Tests live next to the driver in `<name>_test.go`. Two layers:

1. **Unit tests** for pure helpers (path joining, config parsing, error
   mapping) — no network, fast, always run.
2. **Integration tests** against an in-process server (see the FTP,
   SFTP, WebDAV tests for templates). Use `net.Listen("tcp",
   "127.0.0.1:0")` for an ephemeral port and `t.Cleanup` to tear down.
   For HTTP-API-backed drivers (Dropbox, GDrive, OneDrive, S3), use
   `httptest.NewServer` with a fake that replays the provider's JSON
   envelope — see the Dropbox and GDrive tests for the pattern.

Required coverage:

- All happy paths for `Mount`, `Stat`, `ListDir`, `OpenFile`,
  `CreateFile`, `Mkdir`, `Remove`, `Rename`.
- `Stat` on a file vs. a directory (IsDir must be correct).
- `Stat` on a missing path (error must be returned).
- At least one streaming-write test with a payload ≥ 64 KiB to exercise
  the streaming path rather than the happy-small-file path.
- Auth failure (wrong password, bad token, etc.).
- All the "not connected" guards.

## The C-ABI wrapper

Every driver has a `cmd/<name>/` that exposes its operations via
cgo as `<name>_mount`, `<name>_unmount`, `<name>_stat`, … functions.
`hack/genabi` writes it: add the driver to
[hack/genabi/drivers.go](../hack/genabi/drivers.go), naming the optional
capabilities it implements, and run `chore generate`. An export every driver
should have goes into [hack/genabi/templates](../hack/genabi/templates).
Never edit the output; `chore check:generated` refuses it.

Rules:

- All cgo conversions (`C.CString`, `C.GoString`, `C.CBytes`, `C.free`)
  happen in the wrapper itself. The `pkg/api/cgo` helpers only deal in
  pure Go types — `*C.char` can't cross package boundaries in cgo.
- Every function that returns memory to the caller allocates it with
  `C.CString` / `C.CBytes` and documents that the caller must free it
  via `<name>_free`.
- Error codes: `0` success, `1` generic failure, `-1` bad input.
  Detailed error text comes back via the `outJSON` out-parameter.

## The combined dispatcher

The [`cmd/networkfs`](../cmd/networkfs/main.go) package blank-imports
every driver and exposes a single `networkfs_*(driver_type, ...)`
C-ABI that routes each call to the right backend. When you add a new
driver, add a blank import at the top of `cmd/networkfs/main.go`
alongside the existing ones — that's all the dispatcher needs to see a
new type id.

Consumers can either link the per-driver archives (`libftp.a`, `libs3.a`,
etc.) individually or link the combined `libnetworkfs.a` and get every
backend in one go.

## CI hookup

CI builds every driver's archive with `chore archives:host`, on Linux and on macOS.
It reads `DRIVERS` in [`chores.yml`](../chores.yml): add the new driver's name there, not in
the workflow, and add the same blank import to `cmd/networkfs/main.go` so the
combined archive keeps covering everything.

## S3 test server

The S3 driver is tested against a real S3 server rather than a fake:
[stupid-simple-s3][sss3] (sss3), pinned to **v1.0.7**. It replaced MinIO,
whose `minio/minio` image stopped resolving on Docker Hub
([#7](https://github.com/antimatter-studios/go-networkfs/issues/7)).

Two ways in, same server and same version:

| | How | Needs Docker |
|---|---|---|
| `chore test:s3` (`chore servers:up -- s3-native`) | [`scripts/sss3-server.sh`](../scripts/sss3-server.sh) fetches the release binary for the host platform, checks it against the published SHA-256, runs it from `build/sss3` | no |
| `chore servers:up` / `chore test` | `ghcr.io/espebra/stupid-simple-s3:1.0.7` on the shared test network | yes |

The native path is the default for the S3 driver alone, because sss3 is a
single static binary and the other servers are not. It is what makes the S3
tests runnable on a laptop, macOS included, with nothing installed by hand.
CI keeps the container so every server is reached by name on one network.

`STUPID_BUCKET_NAME` creates the bucket at startup. That matters for the C
harness in [`test/cabi/test_s3.c`](../test/cabi/test_s3.c), which has no way
to create one: the Go tests make their own through the API, the C one cannot.
MinIO needed a `docker exec ... mkdir` into its data directory for this; sss3
does not, so the container path no longer reaches inside a running server.

### What sss3 does not implement

Verified against v1.0.7 and v2.0.12 — both behave the same. None of these is
reached by the driver, which is why sss3 is a fair stand-in, but a driver
change that started using one would go green locally and be wrong:

- **`ListBuckets` (`GET /`)** — returns `NoSuchBucket`. The driver checks a
  named bucket with `BucketExists`, which works.
- **`UploadPartCopy`** — server-side multipart copy, which minio-go uses for
  `ComposeObject` and for `CopyObject` of objects over 5 GiB. Single-part
  `CopyObject` works, and that is what `Rename` uses.
- **`max-keys`** — ignored; the server returns the whole listing. The driver
  passes `MaxKeys: 1` in `Stat`'s directory probe as a hint and reads one
  event before cancelling, so it is correct either way, just not short-circuited
  server-side.

**All three are asserted, not only written down here.** `s3/s3_gaps_test.go`
(tag `s3_integration`, so `chore test:s3` runs it) probes the server for each
with the same minio-go client the driver builds and requires the gap to still
be there. The day sss3 implements one the suite goes red, which is the moment
this list needs revisiting and the only moment anybody would otherwise notice.
`scripts/tests/s3-server-gaps.sh` covers the other direction — the driver
starting to call one — which no test against this server can see, because the
call would fail here and work against AWS.

The one that cannot be grepped for is `CopyObject` over 5 GiB: minio-go
switches to the multipart copy path inside the library, so `Rename` is already
one large file away from `UploadPartCopy` with nothing in the suite to catch
it. Issue #11 has the measurements.

[sss3]: https://github.com/espebra/stupid-simple-s3
