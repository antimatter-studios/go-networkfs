# go-networkfs — Roadmap

A prioritised plan for making this library actually useful as the backing
layer for any consumer that wants "one API, N remote
filesystems." Effort is a rough guide: **S** ≤ 1 day, **M** 1–3 days,
**L** 1 week+.

Sections are ordered by when they should land, not by theme.

---

## P0 — correctness and safety (ship first)

These are actual bugs or footguns that will bite real users. Do these
before anything else.

### 1. Fix `Stat` misclassifying files as directories · S
[ftp/ftp.go](../ftp/ftp.go) falls back to `client.List(absPath)` when
`GetEntry` fails, and unconditionally marks the entry as `IsDir: true`. On
lenient servers (including our `goftp.io/server/v2` test rig) `List` on a
file path succeeds, so every such Stat returns the wrong type. The FTP
test currently has an assertion relaxed to hide this.

**Fix:** `Stat` should list the *parent* directory and find the entry
whose name matches the basename. This works on every FTP server. Keep
the fast path on `GetEntry` for servers that support MLST.

### 2. Stop silently disabling TLS verification for FTPS · S
[ftp/ftp.go:99](../ftp/ftp.go#L99) hardcodes `InsecureSkipVerify: true`.
That turns FTPS into opportunistic encryption — a MITM can trivially
impersonate the server. Accepting self-signed certs is a legitimate need,
but it must be opt-in:

```
"ftps": "true",
"ftps_insecure": "true",   // only then skip verification
"ftps_ca_file": "/path.pem"  // pin a CA bundle
```

### 3. Streaming I/O across the public API · M — DONE
Two memory hogs today:

- `ftpWriter` in [ftp/ftp.go:259](../ftp/ftp.go#L259) buffers the **entire**
  file in RAM until `Close()`, then calls `STOR`. Uploading a 4 GB backup
  uses 4 GB of RAM.
- `ftp_openfile` / `ftp_writefile` in [ftp/cmd/ftp/main.go](../ftp/cmd/ftp/main.go)
  round-trip the whole file through a single `ByteSlice`. Same problem
  plus an extra Go→C copy.

**Fix:** pipe through `io.Pipe` so `Write` on the returned `WriteCloser`
sends directly over the data connection; close stops the STOR. On the
C-ABI, replace the one-shot byte slice exports with a handle-based API:

```
int64_t fs_open(int mount_id, const char* path, int mode);
int     fs_read(int64_t handle, void* buf, size_t len, size_t* out_n);
int     fs_write(int64_t handle, const void* buf, size_t len);
int     fs_seek(int64_t handle, int64_t off, int whence, int64_t* new_off);
int     fs_close(int64_t handle);
```

**Done:** streaming reads and writes go through `OpenReader`/`OpenWriter`
and the handle-based C ABI (`open_read`, `read`, `read_at`, `open_write`,
`write`, `commit`, `abort`, `close`) instead of a seek; `read_at` provides
random access on an open download without moving its sequential position.

### 4. Propagate `context.Context` end-to-end · M — DONE
Every method on [pkg/api.Driver](../pkg/api/driver.go) takes a
`context.Context` first, as does `api.MountManager`. Every driver passes it
to its blocking client calls; cancelling or expiring the context returns an
error wrapping `context.Canceled` or `context.DeadlineExceeded` promptly,
and the mount remains usable. Both C libraries create a context per call,
with a deadline configured by `deadline_ms` in the mount config,
`networkfs_set_deadline_ms` or `<driver>_set_deadline_ms`, or
`NETWORKFS_CALL_TIMEOUT_MS`, and return code `4` when it expires. Tests cancel blocked `Stat`, `ListDir` and
`OpenFile` calls against an httptest server.

### 5. Reconcile "one driver per mount" vs. the interface signature · S — DONE
`mountID` is dropped from the driver boundary: `api.Driver`, the eight
drivers, their optional capabilities (`Thumbnailer`, `ConditionalDriver`,
`DirStreamer`), the Go helpers and the cgo dispatcher use the driver
instance selected by `MountManager`, which owns the ID-to-driver table.
Each driver instance still serves one mount; the C ABI entrypoints keep
their public `mount_id` signatures.

**Decision:** drop `mountID` from the interface and let `MountManager` own
the map (the roadmap recommendation), rather than making drivers hold
`map[int]*session` internally.

### 6. The `DriverError` value-vs-pointer trap · S
`Error()` has a pointer receiver, so `return api.DriverError{…}` silently
fails to compile as an `error`. We already hit this during the cgo
refactor. Either give `Error()` a value receiver, or add a vet-lint CI
step that catches it.

---

## P1 — implementations (unlock real value)

**Status: mostly landed.** The driver registry grew from five slots to
eight; all eight are now real implementations rather than stubs. FTP,
SFTP, SMB, Dropbox, and WebDAV came from this branch's work; Google
Drive, S3, and OneDrive landed from the upstream merge. The historical
notes below are retained for context on each driver's library choice
and config shape.

### 7. SFTP driver · M — DONE
Shipped on `github.com/pkg/sftp` over `golang.org/x/crypto/ssh`.
Integration tests run against `github.com/gliderlabs/ssh` in-process.

### 8. WebDAV driver · S — DONE
Shipped on `github.com/studio-b12/gowebdav`. Integration tests run
against `golang.org/x/net/webdav` via `httptest.NewServer`.

### 9. SMB driver · M — DONE
Shipped on `github.com/hirochachacha/go-smb2`. Integration tests live
behind a build tag (`smb_integration`) because no embeddable Go SMB
server exists.

### 10. Dropbox driver · M — DONE
Shipped as a raw v2 HTTP client. Integration tests run against an
`httptest.Server` fake. Token refresh story still owed — the config map
takes a pre-minted access token for now (see §16 for the longer-term
secret-storage plan).

### 11. Upstream drivers stabilisation · S
Google Drive (type 6), S3 (type 7), and OneDrive (type 8) landed in
the upstream merge. Each refreshes OAuth tokens transparently where
the provider requires it; the combined `libnetworkfs.a` dispatcher
covers them alongside the original five. Remaining work:

- Port the httptest-based integration-test pattern (Dropbox /
  WebDAV style) to any of the three drivers that don't already have
  one, so CI exercises their JSON envelopes without live credentials.
- ~~Document auth flows in `docs/DRIVERS.md`.~~ Done: see
  [Authenticating the cloud drivers](DRIVERS.md#authenticating-the-cloud-drivers).
- Audit their error-mapping against the shared sentinels in
  `pkg/api/driver.go` so consumers can distinguish `ErrNotFound` from a
  generic `DriverError` consistently.

---

## P2 — performance

### 12. Connection pooling and keep-alive · M — DONE
Every operation on the FTP driver reuses one `ServerConn`. That's fine
for the TUI but pathological for parallel workloads: a recursive walk
serialises on one command channel. The FTP driver now has a per-mount
pool sized by `pool_size` (default 5, positive integer; invalid values
are a config error) and keeps idle pooled connections alive every
`keepalive_interval` (default 30s, positive Go duration; invalid values
are a config error). The keepalive sends `PWD` — the equivalent no-op
command the client library exposes — and closes and drops a connection
whose keepalive is rejected. Pool limits, reuse, keepalive and closing
while a transfer is active are covered by unit/integration tests.

### 13. Stat / ListDir cache · M
For a file-browser UI, walking the same tree repeatedly is common. Add
an opt-in LRU keyed by `(mountID, path)` with a short TTL (5–30s). Bust
on any mutating op (`Mkdir`, `Remove`, `Rename`, `CreateFile`).

### 14. Benchmarks · S — DONE
**Done:** `chore bench` runs `ftp/bench_test.go` against the in-process
server and fails if no benchmark reports a result. Client, server and
loopback share the process, so the figures compare revisions of this
driver; they do not predict a real network.

| Benchmark | Iterations | Time/op | Throughput | B/op | allocs/op |
|---|---:|---:|---:|---:|---:|
| `Upload/1MB` | 2,376 | 0.492 ms | 2,132 MB/s | 72,023 | 137 |
| `Upload/10MB` | 309 | 3.73 ms | 2,814 MB/s | 72,010 | 137 |
| `Upload/100MB` | 40 | 35.8 ms | 2,928 MB/s | 72,057 | 138 |
| `ListDir/10000` | 38 | 31.5 ms | | 21,589,677 | 300,255 |
| `Stat/cold` | 3,962 | 0.260 ms | | 40,497 | 366 |
| `Stat/warm` | 69,956 | 0.0171 ms | | 2,437 | 57 |

Measured 2026-12-22 in one run at the default 1s benchtime: AMD Ryzen 9
9950X (32 threads), linux/amd64, go1.27.4, files on btrfs. The host was
shared and busy (load average 22), so the times are rough; the
allocation counts are the steadier baseline. Upload memory does not grow
with the file's size.

There is no metadata cache yet (§13), so `Stat/cold` is a new mount and
its first Stat, and `Stat/warm` is a Stat over a pooled connection. A
cache hit needs its own benchmark when §13 lands.

### 15. Zero-copy on the C boundary · M
The current C-ABI always goes `[]byte → C.CBytes → C.free`. For reads
larger than ~1 MB, expose a `fs_read_into(handle, void* buf, size_t
len)` variant where the caller supplies the buffer. Avoids the double
allocation.

---

## P3 — security and secrets

### 16. Credential storage abstraction · M — DONE
Plaintext passwords in `map[string]string` is a bad default — they'll
end up in crash dumps, process listings, and log lines. Define a
`Secret` type:

```go
type Secret interface { Reveal() string; Zero() }
```

Drivers take `Secret` instead of plain strings; in-memory implementation
wipes the bytes on `Zero`. For host apps, wire up Keychain
(macOS) / Keystore (Android) / DPAPI (Windows) implementations.

**Done:** `api.Secret` and `api.MemorySecret`; `api.MountWithSecrets` for
every driver, beside the plain config map, which still works; and
`_mount_secrets` in every archive, whose caller owns and wipes the buffers.
A host's store plugs in through `api.SecretStore` and `api.LoadSecrets`,
tested with an in-memory fake. `api.MemorySecret.RevealInto` and
`api.RevealInto` copy a credential into a caller-owned byte slice the caller
can wipe, and every C ABI `*_free`/`networkfs_free` zeroes a returned string
before freeing it. Drivers still receive strings inside `Mount`, because the
protocol libraries take strings: those copies cannot be wiped.

**Supported platform:** Linux, through `pkg/secretservice`, which keeps secrets
in the freedesktop.org Secret Service. CI stores, looks up and deletes secrets
in a real GNOME Keyring. KWallet offers the same API and is not tested.

**Not included:** macOS Keychain, Android Keystore and Windows DPAPI backends.
Each needs its platform to be tested on.

### 17. SMB3 encryption / SSH strict host-key checking · DONE
SFTP checks `known_hosts` by default, with `insecure_host_key=true` as the
explicit opt-out.

SMB3 encryption is opt-in rather than forced-on by default (owner ruling on
#188: this is a client, not a server). `smb_encrypt=required` requires an
encrypted session or share and fails closed when the server does not
negotiate encryption; `smb_encrypt=off` is the default so existing SMB2 and
plaintext mounts keep working. Servers that enable or require encryption are
honoured automatically, and invalid `smb_encrypt` values are refused.

### 18. `govulncheck` in CI · S
One-line workflow addition. Catches known CVEs in transitive deps (SSH,
TLS, compression, parsing — all areas we pull in as the drivers land).

---

## P4 — developer experience

### 19. Code generation for C-ABI wrappers · DONE
The eight `<driver>/cmd/<driver>/` wrappers were near-identical cgo
boilerplate copied by hand. `hack/genabi` now writes them from one set of
templates and a per-driver spec (`hack/genabi/drivers.go`), so an export
added to a template reaches every driver:

```
chore generate          write the wrappers
chore check:generated   fail if the committed files differ
```

The output is committed, so building an archive does not need the
generator. `chore lint`, which CI runs, includes `check:generated`, and
`scripts/tests/generated-wrappers.sh` proves that it refuses a hand edit.
The combined `cmd/networkfs` wrapper is still written by hand.

### 20. One entry point · DONE
Done, and then done again. A `Makefile` landed first and grew to 406
lines and 35 targets, owning the server containers and every real test
entry point while `chores.yml` and the CI workflow each did some of the
same work differently — three ways to run the tests and no single
definition of a full run (issue #8). The Makefile is gone; `chore` is
the only entry point, its logic lives in `scripts/`, and every CI job
runs one of its tasks:

```
chore test:unit     no server, no container
chore test:native   the same with -race and a coverage profile
chore test          everything CI runs: nine servers, every driver's
                    tagged integration tests and the C ABI, in containers
chore bench         the FTP benchmarks; fails if none ran
chore archives      the nine c-archives into dist/
chore tui           build the TUI
chore coverage:html open the HTML report
```

`chore --list` is the full set; [chores.yml](../chores.yml) says why
each task is shaped the way it is.

### 21. Linting · S
Add `golangci-lint` with a conservative config (govet, staticcheck,
errcheck, gofmt, unused, revive). Run in CI. Catches most of the §6
class of bugs at review time.

### 22. `examples/` directory and executable godoc · S
One example per use case:

- `examples/list/` — list a remote directory
- `examples/upload/` — stream a file
- `examples/walk/` — recursive walk

Each `main.go` kept short enough to read in one screen; they double as
copy-paste starter code.

### 23. "How to write a driver" guide · S
A short `docs/DRIVERS.md` covering:

- the five required files (`<name>/<name>.go`, `<name>/<name>_test.go`,
  `<name>/cmd/<name>/main.go`, plus schema entry in the TUI)
- error mapping (what wraps `ErrNotFound` vs. a generic `DriverError`)
- the interface contract (which methods must be idempotent, what paths
  look like, how roots are joined)
- how to run integration tests locally

---

## P5 — platform packaging

### 24. Release workflow producing per-platform archives · M · ✅ done
A `v*` tag runs `.github/workflows/release.yml`, which attaches the nine
archives and their generated headers to the tag's GitHub release:

- `darwin-universal`: `darwin/amd64` and `darwin/arm64`, `lipo`-merged on a Mac.
- `linux-amd64`, and `linux-arm64` via `aarch64-linux-gnu-gcc`.
- `windows-amd64` via MinGW-w64, so `.a` files rather than MSVC's `.lib`.

The release is published only after every platform has built and the whole
set of 72 files has been checked and uploaded; anything less stays a draft.

### 25. iOS / Android targets · L · ✅ done
The release of §24 also carries the combined `libnetworkfs` for mobile, under
the same all-or-nothing rule:

- `networkfs.xcframework.zip`: static archives for `ios-arm64`,
  `ios-arm64-simulator` and `ios-x86_64-simulator`, the two simulator slices
  `lipo`-merged because an `.xcframework` holds one library per platform.
- `networkfs.aar`: a `.so` per ABI (`arm64-v8a`, `armeabi-v7a`, `x86_64`) in a
  Prefab package, so CMake consumers get the C header and the library.

Not `gomobile bind`: it would generate a second API over Go types, where these
carry the C ABI every other platform has. One library rather than nine,
because each would bring its own Go runtime into the application.

`ci.yml` builds both, iOS in `test-macos` and Android in `mobile-android`,
and links a C program against each slice and ABI.

### 26. Semver + CHANGELOG · S
Start tagging `v0.1.0` now while the API is still fluid; bump minor on
every interface change (P0 §4 and §5 will be the first breaks). Keep a
hand-written `CHANGELOG.md` — `git log` is not a changelog.

---

## P6 — observability

### 27. Structured logging hook · S — DONE
Drivers are currently silent. Add a logger interface on `api.Driver`
(optional — set via `WithLogger(...)`) so consumers can see retries,
reconnects, slow ops. Use `log/slog` (std lib) so we don't pick a
flavour for downstream users.

**Done:** `api.WithLogger` attaches a `*slog.Logger` to one mount through the
context given to `Mount`, so `api.Driver` did not change; `api.WithSlowThreshold`
sets what counts as slow. Every driver logs the reconnects, retries and token
refreshes it makes, and its slow operations, at the levels the README's Logging
section lists. The default discards.

**Not included:** the C ABI. Logging is scoped to Go callers; a C host gets no
callback.

### 28. Metrics / tracing hooks · M — DONE
A tiny `Observer` interface with `OpStart(op, path)` /
`OpEnd(op, path, err, dur)`. Host apps wire it to OpenTelemetry or
Prometheus if they care; default is a no-op. Same pattern as §27.

**Done:** `api.WithObserver` attaches an `api.Observer` to one mount through the
context given to `Mount`, so `api.Driver` did not change. Every driver reports
each public operation, and each read, write, close and abort of an open file.
Nothing is reported once the mount has ended.

**Not included:** the C ABI. The hook is scoped to Go callers; a C host has the
counters of `networkfs_get_stats`.

---

## P7 — capability breadth

These aren't urgent but they're what real filesystems have. Implement
when a consumer actually needs them.

- **Random access** (`ReadAt(off, len)`) · DONE — optional
  `api.RangeReader` capability and `api.ReadAt`: every driver implements
  it with its native range request (FTP `REST`, SFTP/SMB offsets,
  WebDAV/S3/Dropbox/Google Drive/OneDrive `Range:`) and returns `io.EOF`
  only when no bytes remain before the requested end. A driver without
  the capability returns `api.ErrNotSupported`. The C ABI exports
  `networkfs_read_at` (and each per-driver `_read_at`) on a download
  handle without moving its sequential position: `0` bytes, `1` failure,
  `2` end of file, `3` driver without the capability.
- **Symlinks** (`Readlink`, `Symlink`) · DONE — optional
  `api.Readlinker` and `api.Symlinker` capabilities; `api.Readlink` and
  `api.Symlink` return `api.ErrNotSupported` without attempting the
  operation for drivers that don't implement them. SFTP implements both,
  and the C ABI exports `networkfs_readlink`/`networkfs_symlink` (and
  `sftp_readlink`/`sftp_symlink`) with return code `2` for a driver without
  the capability. WebDAV doesn't support symlinks; FTP's `SITE SYMLINK` is
  not exposed.
- **Free space / quota** · DONE — optional `api.StatFSer` returning
  `api.FSInfo` (total, free, used and available bytes); `api.StatFS(path)`
  returns `api.ErrNotSupported` without attempting anything for drivers
  that don't implement it. SFTP implements it through the server's
  `statvfs@openssh.com` extension, and the C ABI exports
  `networkfs_statfs`/`sftp_statfs` with return code `2` for a driver
  without the capability.
- **Recursive Walk** — a free function on top of the interface, not a
  driver method; `filepath.WalkDir` equivalent.
- **Glob** / **search** — same: free function.
- **Checksums** — `Checksum(ctx, driver, path, algo)` through the
  optional `Checksumer` capability, with `ErrNotSupported` for drivers
  without it and `ErrUnsupportedAlgorithm` for an algorithm the driver
  cannot compute. S3 reads the object's ETag with HEAD (MD5 for a
  single-part object), FTP asks the server through `HASH` or legacy
  `XCRC`/`XSHA`/`XMD5`, and Dropbox reads `content_hash` from metadata;
  none downloads the file. The C ABI exports `networkfs_checksum` and the
  per-driver `s3_checksum`/`ftp_checksum`/`dropbox_checksum`.
- **Atomic rename-over** · DONE — `RenameOver(ctx, driver, oldPath, newPath)`
  through the optional `RenameOverer` capability replaces an existing
  target atomically as the server supports it: WebDAV in one `MOVE` with
  `Overwrite: T`, and SFTP through `posix-rename@openssh.com`.
  `api.RenameOver` returns
  `api.ErrNotSupported` for drivers that cannot guarantee replacement and
  never emulates it with remove-then-rename. The C ABI exports
  `networkfs_rename_over`, with `2` for no capability.

---

## P8 — housekeeping

Small cleanups that don't need a roadmap entry but should land soon:

- Remove the stray empty `tui/` directory at repo root (artifact of a
  `go build ./cmd/tui` run without `-o`).
- Move the cgo `cmd/*/main.go` files into a build tag (`//go:build
  cgo_archive`) so coverage numbers reflect only non-generated code —
  current 29.1% total is misleading.
- Add a matrix cell for `macOS-latest` and `windows-latest` in CI to
  catch platform-specific path handling before consumers do.
- README currently implies a unified `cmd/nfs` dispatcher that doesn't
  exist; either build it or remove the section.

---

## Suggested execution order

If I had to pick one thing to do each week:

1. Week 1 — P0 §1, §2, §5, §6 (bug sweep, one day each).
2. Week 2 — P0 §3 streaming I/O + P0 §4 context plumbing (interface
   break window; do them together).
3. Week 3 — P1 §7 SFTP (biggest missing driver by far).
4. Week 4 — P1 §8 WebDAV + P4 §19 codegen (WebDAV is fast, codegen
   tames the cgo duplication before SMB/Dropbox land).
5. Week 5 — P1 §9 SMB, §10 Dropbox.
6. Week 6 — release workflow (P5 §24).

After that the priorities are driven by whatever the first real
consumer hits first.
