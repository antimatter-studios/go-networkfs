# go-networkfs — multi-protocol network filesystem clients (Go)

Eight network filesystem drivers — FTP, SFTP, SMB, Dropbox, WebDAV,
Google Drive, S3, OneDrive — behind one Go interface (`api.Driver`).
Builds either as a Go library or as `c-archive` static `.a` files (one
per driver, plus a combined `libnetworkfs.a` dispatcher) for embedding
in Swift, Objective-C, C++, or any language that speaks cgo. MIT
licensed — see [LICENSE](LICENSE).

## Drivers

| Protocol | Type ID | Status | Upstream client | Notes |
|---|---|---|---|---|
| FTP | 1 | working | `github.com/jlaffaye/ftp` | active/passive, FTPS with system-root verification (`ftps_insecure` / `ftps_ca_file` opt-ins) |
| SFTP | 2 | working | `pkg/sftp` + `x/crypto/ssh` | password + key auth, `known_hosts`, optional SSH agent |
| SMB | 3 | working | `hirochachacha/go-smb2` | SMB2/3, NTLMv2, optional `domain` field, opt-in SMB3 encryption (`smb_encrypt=required`) |
| Dropbox | 4 | working | `dropbox-sdk-go-unofficial/v6` | OAuth2 (`app_key` + `refresh_token`, or legacy `access_token`); upload sessions above 150 MiB in 8 MiB chunks; thumbnails via `Thumbnailer` |
| WebDAV | 5 | working | `studio-b12/gowebdav` | streaming uploads; `insecure` opt-in for self-signed |
| Google Drive | 6 | working | stdlib (Drive v3 REST + OAuth2) | reactive (HTTP 401) token refresh |
| S3 | 7 | working | `minio/minio-go/v7` | S3 + S3-compatible (MinIO, R2, Backblaze, etc.); `path_style`, `prefix`, `secure` knobs |
| OneDrive | 8 | working | stdlib (Microsoft Graph v1.0 + OAuth2) | refresh ahead of expiry and retry on 401; resumable upload sessions for large files; refresh-token rotation used during the mount |

All drivers implement `Mount`, `Unmount`, `Stat`, `ListDir`, `OpenFile`,
`CreateFile`, `Mkdir`, `Remove`, `Rename`. Optional capabilities:

- **`Thumbnailer`** — Dropbox / Google Drive / OneDrive. Each driver hits
  the provider's native thumbnail endpoint (Dropbox `get_thumbnail_v2`,
  GDrive `thumbnailLink` CDN URL with `=s<px>` resize, OneDrive
  `/items/{id}/thumbnails`) and never downloads the source file. Size
  buckets follow Dropbox's enum (32/64/128/256/480/640/960/1024/2048 px);
  drivers map the requested size onto the closest provider bucket.
  FTP/SFTP/SMB/WebDAV/S3 deliberately don't implement `Thumbnailer` —
  these protocols have no native thumbnail API and the driver layer
  refuses to lie about that. Consumers can layer client-side thumbnail
  generation on top of cached file bytes if they want thumbnails for
  those protocols. The C ABI exports `networkfs_get_thumbnail` (and
  `dropbox_get_thumbnail`/`gdrive_get_thumbnail`/`onedrive_get_thumbnail`),
  returning `2` for no capability and `3` for failure.
- **`RangeReader`** — every driver. `ReadAt(ctx, path, offset, length)`
  returns up to `length` bytes starting at `offset` using the protocol's
  native range request: FTP `REST`, SFTP/SMB offsets, and WebDAV/S3/
  Dropbox/Google Drive/OneDrive `Range:`. It returns `io.EOF` only when no
  bytes remain before the requested end; a short tail still returns its bytes
  with a nil error. `api.ReadAt` returns `api.ErrNotSupported` without
  attempting anything for a driver without the capability. The C ABI exports
  `networkfs_read_at` (and each per-driver `_read_at`) with status `0` bytes,
  `1` failure, `2` end of file and `3` no capability.
- **`Readlinker` / `Symlinker`** — SFTP. `Readlink` returns the target
  stored in a symbolic link and `Symlink` creates one. The target is stored
  verbatim: a relative target resolves from the link's directory on the
  server. The other drivers don't implement these capabilities, and
  `api.Readlink`/`api.Symlink` (and the C ABI) return
  `api.ErrNotSupported` without attempting the operation.
- **`StatFSer`** — SFTP. `StatFS` returns an `api.FSInfo` with the
  filesystem's total, free, used and available bytes from the server's
  `statvfs@openssh.com` extension: used is total minus free, and available
  is the space a non-root caller may use. The other drivers don't implement
  this capability, and `api.StatFS` (and the C ABI) return
  `api.ErrNotSupported` without sending anything.
- **`Checksumer`** — S3 / FTP / Dropbox. `Checksum` returns the
  server-computed hash of a remote file without downloading it: S3's
  ETag (MD5 for single-part objects), FTP's `HASH` or legacy
  `XCRC`/`XSHA`/`XMD5` command, and Dropbox's native `content_hash`.
  A driver that implements the capability but cannot compute the
  requested algorithm returns an error matching
  `api.ErrUnsupportedAlgorithm`; drivers without the capability return
  `api.ErrNotSupported` without attempting anything. The C ABI exports
  `networkfs_checksum` (and `s3_checksum`/`ftp_checksum`/
  `dropbox_checksum`), returning `2` for no capability and `3` for an
  unsupported algorithm.
- **`RenameOverer`** — WebDAV / SFTP (where the server offers
  `posix-rename@openssh.com`). `RenameOver` moves a file or directory
  onto an existing target atomically as the server supports it: a
  concurrent reader sees either the old target or the source's contents,
  never a missing target, and a failed move leaves both paths unchanged.
  WebDAV uses one `MOVE` with `Overwrite: T`, and SFTP
  `posix-rename@openssh.com`. Drivers that cannot guarantee atomic
  replacement do not implement the capability: `api.RenameOver` (and the
  C ABI) return `api.ErrNotSupported` without attempting anything,
  never emulating it with remove-then-rename. The C ABI exports
  `networkfs_rename_over` (and `sftp_rename_over`/`webdav_rename_over`),
  returning `2` for no capability and `1` for failure.
- **`StatsProvider`** — every driver. HTTP-based drivers (Dropbox /
  GDrive / OneDrive / WebDAV / S3) wire the shared `CountingTransport`
  into their `*http.Client`. Socket-based drivers (FTP / SFTP / SMB)
  inject a `CountingConn` net.Conn wrapper at dial time so byte counts
  reflect what's actually on the wire (FTPS ciphertext included). Op
  semantics differ slightly: HTTP transports count request/response
  pairs; socket transports count Read/Write syscalls. Surfaced through
  `MountManager.Stats(mountID)` and `networkfs_get_stats(mountID)` (and each
  per-driver `_get_stats`) in the C ABI.

### Configuration keys

Passed to `Mount` as `map[string]string` (Go) or a JSON object (C ABI).

| Driver | Keys |
|---|---|
| FTP | `host`, `port`, `user`, `pass`; optional `ftps`, `ftps_insecure`, `ftps_ca_file`, `pool_size` (connections, default 5), `keepalive_interval` (duration, default 30s) |
| SFTP | `host`, `port`, `user`, `pass` or `private_key`; optional `use_ssh_agent`, `insecure_host_key`, `known_hosts` |
| SMB | `host`, `share`, `user`, `pass`; optional `port`, `domain`, `smb_encrypt` (`off` default, or `required`) |
| WebDAV | `url` (or `host`+`port`+`path`), `user`, `pass`; optional `insecure`, `scheme` (`https` default for `host`+`port`; `http` opts into cleartext) |
| Dropbox | `app_key` + `refresh_token` (preferred) or `access_token`; optional `api_base_url`, `upload_threshold` (bytes, default 150 MiB), `upload_chunk_size` (bytes, default 8 MiB) |
| GDrive | `client_id`, `client_secret`, `refresh_token`; optional `access_token` ([guide](docs/DRIVERS.md#google-drive-authentication)) |
| S3 | `endpoint`, `bucket`, `access_key_id`, `secret_access_key`; optional `region` (default `us-east-1`), `session_token`, `secure`, `use_path_style`, `prefix` ([guide](docs/DRIVERS.md#s3-authentication)) |
| OneDrive | `client_id`, `refresh_token`; optional `client_secret` (empty for PKCE public client) ([guide](docs/DRIVERS.md#onedrive-authentication)) |

## Features

**Transport-level:**
- `pkg/api/CountingTransport` — `http.RoundTripper` wrapper that tallies
  request/response body bytes and op counts atomically per mount. Used
  by the five HTTP-based drivers.
- `pkg/api/CountingConn` — `net.Conn` wrapper providing the same atomic
  byte/op counters for the three socket-based drivers (FTP/SFTP/SMB).
  Wraps the raw TCP conn before any TLS or SSH layer, so byte counts
  match what an external network monitor would see.
- HTTP token refresh built into `gdrive` and `onedrive`: both retry
  once after a 401 with the request body rewound so the retried
  request matches the original; `onedrive` also refreshes proactively
  when less than 60 seconds remain on the access token.
- Rotation-aware refresh tokens (OneDrive issues a new one per
  refresh; the driver uses it for the rest of the mount and the host can
  read the current one through `RefreshToken` / `networkfs_get_refresh_token`
  and mount again with it — see #223).

**Driver-level:**
- Streaming reads through `io.ReadCloser`, streaming writes through
  `io.WriteCloser` for SFTP / SMB / WebDAV / S3.
- OneDrive `createUploadSession` for files larger than the simple PUT
  ceiling (chunked PUTs with `Content-Range`, retry per chunk).
- Dropbox `upload_session` start/append/finish for files above
  `upload_threshold` (150 MiB by default), sent in sequential
  `upload_chunk_size` chunks (8 MiB by default); smaller files stay on
  single-shot `/files/upload`.
- Provider-native thumbnails via the `Thumbnailer` capability for
  Dropbox / Google Drive / OneDrive — never downloads the source file.
- Provider-native checksums via the `Checksumer` capability for S3 / FTP /
  Dropbox — never downloads the source file.
- Atomic rename-over via the `RenameOverer` capability for WebDAV / SFTP
  (`posix-rename@openssh.com`) — replaces an existing target in one
  server operation.
- FTPS verifies against system roots by default (no silent
  `InsecureSkipVerify`); `MinVersion` pinned to TLS 1.2.
- SFTP enforces `known_hosts` strict checking unless
  `insecure_host_key=true` is explicit.
- SMB3 encryption is opt-in with `smb_encrypt=required`; the default is
  `off` so SMB2 and plaintext servers keep working. Servers that enable or
  require encryption are honoured automatically, and a required mount fails
  closed when the server does not negotiate it.

**Helpers (`pkg/fsutil`):**
- `Walk` — recursive traversal on top of any `api.Driver`. Honours a
  `SkipDir` sentinel like `filepath.WalkDir`; list-failures are
  delivered to the callback so the walk can resume on peer subtrees.
- `Glob` — pattern matching over `Walk`.
- `Entries`, `WalkStream`, `WalkSeq`, `GlobSeq` — the streaming forms,
  over [paged listings](#paged-directory-listings).

## What works

- Mount / list / stat / read / write / mkdir / rename / remove on every
  driver, exercised by 159 unit + integration tests (see [Test
  contract](#test-contract)).
- `chore archives` builds 9 c-archives (8 per-driver + the combined
  `libnetworkfs.a`) cleanly on Linux and macOS in CI.
- TUI file browser (`cmd/tui`) drives every registered driver
  interactively, including config-form generation per driver schema and
  inline image preview (Kitty / iTerm2 / tmux passthrough).
- `.env.yaml`-based account presets for the docker-compose test rig
  (FTP / SFTP / WebDAV / SMB).
- Dropbox / WebDAV / GDrive / OneDrive integration tests run
  against `httptest.NewServer` fakes — CI exercises the JSON
  envelopes without live credentials.
- S3 integration tests run behind `//go:build s3_integration` against a
  real S3 server — [stupid-simple-s3][sss3], pinned to v1.0.7. `make
  test-s3` fetches the release binary for the host platform, checks it
  against the published SHA-256 and runs it: no Docker, no server
  installed by hand, Linux and macOS alike. CI's containerised job runs
  the same version as `ghcr.io/espebra/stupid-simple-s3:1.0.7`, because
  there every server is a container on one network.

[sss3]: https://github.com/espebra/stupid-simple-s3
- SMB integration tests run behind `//go:build smb_integration` against
  a real SMB server (no embeddable Go SMB server exists).

## Cancellation and deadlines

Every `api.Driver` operation takes a `context.Context` first, and so does
`api.MountManager`. Cancelling a context or letting its deadline pass makes a
blocked `Stat`, `ListDir`, `OpenFile` or other driver call return an error
wrapping `context.Canceled` or `context.DeadlineExceeded` promptly, while the
mount stays usable for later calls.

Both C libraries, `libnetworkfs.a` and the per-driver archives, create a
context per call. Its deadline is the first of these that is set:

1. `deadline_ms` in the mount config, for calls on that mount;
2. `networkfs_set_deadline_ms`, or `<driver>_set_deadline_ms` in a per-driver
   archive, for calls on every mount;
3. `NETWORKFS_CALL_TIMEOUT_MS` in the environment.

With none of them a call waits as long as the server does. A call whose
deadline passes while it waits for the server returns `4`, and where it
returns a message that says `context deadline exceeded`. Some calls differ:

- A mount returns its general failure code instead.
- The handle-based transfers and listings have no deadline.

The deadline of `_openfile` and `_writefile` covers the whole file, so it has
to allow for the largest one. After a `4` from `_writefile`, a `*_if` export or
any other call that changes something, the server may have applied the change,
or may still: look before trying again.

A per-driver archive other than `libwebdav.a` holds one connection and one
mount ID at a time: mounting a second ID while one is live is refused with
`-2` (and `-1` with a message naming both IDs from `<driver>_mount_secrets`),
and every call names only the live ID; any other ID fails with `mount not
found`. Unmounting an unmounted ID succeeds without disturbing the live one.
A mount or unmount that passes its deadline leaves the archive unmounted.

## Logging

Drivers log nothing unless a Go caller attaches a `log/slog` logger to a mount,
through the context it mounts with:

```go
ctx = api.WithLogger(ctx, slog.Default().With("account", "work"))
ctx = api.WithSlowThreshold(ctx, 2*time.Second) // optional; the default is 5s
err := driver.Mount(ctx, config)                // or MountManager.Mount
```

The mount keeps that logger until it ends. Contexts given to later calls do not
change it.

| Level | Message | Attributes besides `driver` and `op` | Logged by |
|---|---|---|---|
| Warn | `reconnecting` | `reason` | FTP, SFTP, SMB |
| Info | `reconnected` | `duration` | FTP, SFTP, SMB |
| Warn | `reconnect failed` | `reason`, `duration` | FTP, SFTP, SMB |
| Warn | `retrying` | `attempt`, `status` or `reason`, `delay` when known | S3, OneDrive, Google Drive, WebDAV |
| Info | `token refreshed` | | OneDrive, Google Drive, Dropbox |
| Warn | `token refresh failed` | `status` or `reason` | OneDrive, Google Drive, Dropbox |
| Warn | `slow operation` | `duration`, `threshold` | every driver |

- `op` is the operation in snake case, such as `stat` or `list_dir`. Dropbox's
  token refreshes have the `op` `token_refresh`, because its OAuth library does
  not say which operation needed one.
- `MountManager` adds the mount ID as `mount`. A caller that holds drivers
  itself names the mount with `logger.With`.
- An event never holds a credential, a path, file contents, a URL, or the text
  of an error or of a server's answer. `reason` is one of a fixed set of words,
  such as `connection closed` or `timed out`.
- `slow operation` times the driver call. Reading or writing an open file, and
  the upload that closing one may do, are not timed: they depend on its size.
- The logger must be quick and safe for concurrent use, and must not use the
  mount it is attached to.
- **The C ABI has no logging.** The hook is for Go callers only: no export takes
  a logger or a callback, and a mount made through a C archive logs nothing.

## Metrics and tracing

A Go caller can attach an `api.Observer` to a mount, through the context it
mounts with, and is told when each operation starts and ends:

```go
type Observer interface {
    OpStart(op, path string)
    OpEnd(op, path string, err error, duration time.Duration)
}

ctx = api.WithObserver(ctx, observer)
err := driver.Mount(ctx, config) // or MountManager.Mount
```

Export what it is told to OpenTelemetry, Prometheus or anything else: the
library depends on none of them. Without an observer nothing is measured, and
open files are the driver's own.

- `op` is the operation in snake case, such as `stat`, `list_dir` or
  `open_file`. An open file adds a `read`, `write`, `close` or `abort` for each
  call; `io.Copy` on SFTP or SMB can make one `read` or `write` of a whole file.
- `path` is the path the driver was called with, and the old one for a rename.
- `err` is the error the operation returned. The end of a file is not one.
- `duration` is how long the caller waited. A streamed listing leaves out the
  time its caller spent on the entries.
- Every start is followed by one end. Unmounting a mount, or replacing it, ends
  what still runs on it with `api.ErrMountEnded`; there are no callbacks after
  that, even for a file still open.
- Paths and errors are not redacted, and an error can repeat a server's answer.
- The observer must be quick and safe for concurrent use, and must not use the
  mount it is attached to.
- **The C ABI has no observer.** The hook is for Go callers only: no export takes
  a callback, and a mount made through a C archive is not observed. A C host has
  the byte and operation counters of `networkfs_get_stats`.

## What doesn't work

- **Paged listings for FTP and SFTP** — their listing calls return a
  directory whole, so a streaming listing of one holds all of it.
- **Connection pooling outside FTP** — FTP has a configurable per-mount
  pool; the other drivers still serialise on a single connection per
  mount. ROADMAP §12.
- **GDrive integration tests** against a fake — only unit tests on pure
  helpers. ROADMAP §11.
- **Atomic rename-over outside WebDAV/SFTP** — SMB, FTP, S3, Dropbox,
  GDrive and OneDrive cannot guarantee atomic replacement; `api.RenameOver`
  returns `api.ErrNotSupported` rather than emulating it.
- **Checksums outside S3/FTP/Dropbox** — only those three implement
  `Checksumer` today; other drivers return `api.ErrNotSupported`.
- **Symlinks outside SFTP** — only SFTP implements `Readlinker` /
  `Symlinker` today; other drivers return `api.ErrNotSupported`.
- **Free-space queries outside SFTP** — only SFTP implements `StatFSer`
  today; other drivers return `api.ErrNotSupported`.
- **Credential stores outside Linux** — `pkg/secretservice` implements
  `api.SecretStore` over the Linux Secret Service; on macOS, Windows and
  Android a host supplies its own. ROADMAP §16.

## Test contract

```
$ go test ./...
ok  cmd/tui          12 tests
ok  dropbox          10 unit + 4 httptest integration
ok  ftp              15 unit + integration (in-process goftp.io server)
ok  gdrive           22 unit (pure helpers; no end-to-end fake yet)
ok  onedrive         30 unit + httptest integration
ok  pkg/api          11 (driver + DriverError)
ok  pkg/api/cgo      6
ok  pkg/fsutil       14 (Walk + Glob)
ok  s3               11 unit + httptest integration
ok  sftp             12 unit + integration (in-process gliderlabs ssh)
ok  smb              7 unit + 4 //go:build smb_integration
ok  webdav           11 unit + httptest integration (x/net/webdav handler)
```

**Total: 159 tests across 12 packages.** All passing on the audit
HEAD. Run with `chore test:native` (race detector + coverage), or
`chore test:unit` to skip the suites that bring up embedded servers.
`chore test` is more than this table: it adds every driver's tagged
integration tests against real servers and the C ABI harnesses, which
is the run whose coverage figure means anything.

Mocked vs. real:
- **In-process fakes:** Dropbox, OneDrive, GDrive, WebDAV
  integration tests use `httptest.NewServer` fakes that mirror the
  real API JSON envelopes — no live credentials needed in CI. S3 has
  these too, and additionally a real server (below).
- **In-process real servers:** FTP (`goftp.io/server/v2`), SFTP
  (`gliderlabs/ssh` + `pkg/sftp`).
- **External services:** SMB (`smb_integration` build tag), Dropbox
  end-to-end (`dropbox_integration` build tag) — both require real
  credentials and are skipped in CI.
- **Real server, no credentials:** S3 (`s3_integration` build tag)
  against stupid-simple-s3 — `chore test:s3` brings one up and takes it
  down, and needs no Docker to do it.
- **Docker harness:** `test-server/docker-compose.yml` brings up
  vsftpd / openssh-sftp / apache-webdav / samba on local ports; four
  matching `.env.yaml` presets feed the TUI directly.

## Roadmap

Curated from [docs/ROADMAP.md](docs/ROADMAP.md). Priorities ordered by
when they should land, not by theme.

**P0 — correctness & safety**
- [ ] FTP `Stat` parent-directory listing (current fast path
      misclassifies files as dirs on lenient servers)
- [ ] FTP `CreateFile` streaming via `io.Pipe` (today buffers entire
      file in RAM until `Close`)
- [x] `context.Context` end-to-end on the `api.Driver` interface
- [x] Drop `mountID` parameter (one driver per mount; `MountManager` owns the ID)

**P1 — drivers**
- [x] Dropbox chunked upload sessions for files > 150 MB
- [ ] httptest fake for GDrive matching the Dropbox/OneDrive pattern
- [x] Auth-flow docs in `docs/DRIVERS.md` for GDrive / S3 / OneDrive

**P2 — performance**
- [x] Per-mount connection pooling (configurable size + keepalive)
- [ ] Opt-in LRU stat/listdir cache with TTL + mutating-op bust
- [ ] `fs_read_into(buf)` zero-copy variant on the C ABI

**P3 — security**
- [x] `Secret` type for credentials, with a host credential-store contract
      and `_mount_secrets` on the C ABI
- [x] Linux Secret Service backend (`pkg/secretservice`)
- [ ] macOS Keychain / Windows DPAPI / Android Keystore backends
- [x] SMB3 encryption opt-in (`smb_encrypt=required`), not required by default

**P5 — packaging**
- [x] Tag-triggered release workflow producing `darwin-universal`,
      `linux-{amd64,arm64}`, `windows-amd64` archives + `.h` files
- [x] iOS `.xcframework` + Android `.aar` artefacts, on the same release

**P6 — observability**
- [x] Structured logging through `api.WithLogger` (`log/slog`, Go callers)
- [ ] Metrics / tracing hooks

**P7 — capability breadth**
- [x] `ReadAt(off, len)` for random access (every protocol supports it)
- [ ] `StatFS(mountID) (FSInfo, error)` for free-space queries
- [x] `Readlink`/`Symlink` on SFTP with an `ErrNotSupported` path for
      drivers that can't
- [x] `StatFS(path)` returning `FSInfo` via `StatFSer` on SFTP, with an
      `ErrNotSupported` path for drivers that can't
- [x] `Checksum(path, algo)` via `Checksumer` on S3, FTP and Dropbox
      with `ErrNotSupported` and `ErrUnsupportedAlgorithm` paths
- [x] `RenameOver` replacing an existing target via `RenameOverer` on
      WebDAV and SFTP (with `ErrNotSupported` when the server or driver
      cannot guarantee it)

## Changelog

### v0.3.0 — 2026-12-11

- Files move through the C ABI as streams through the caller's buffer, and
  a conditional save of any size streams the same way.
- Directories are listed a page at a time, and WebDAV, FTP and SFTP
  directories as the server's answer arrives.
- Conditional write, remove and rename refuse a stale revision on WebDAV;
  `FileInfo` carries the server's revision, and `SameRevision` compares two.
- A remount or unmount closes the old mount's connections without mixing the
  two mounts, and an upload stays with the account where it began.
- WebDAV Digest auth answers MD5-sess, SHA-256 and SHA-512-256, and a
  listing or answer cut short is an error.
- S3 `ListDir` returns entries in key order.
- go.mod requires go1.26.12 and golang.org/x/net v0.64.0, for GO-2026-7049,
  GO-2026-7051 and GO-2026-7052.

### v0.2.0 — 2026-11-15

- The module path is `github.com/antimatter-studios/go-networkfs`;
  importers change their import paths.
- A WebDAV save over an existing file replaces it, and a failed save keeps
  the original and leaves no temporary upload behind (#71, #68).
- The C exports fail a truncated download (#64) and a write length they
  cannot represent, which used to empty the file (#65).
- The standalone WebDAV archive keeps one connection per mount ID (#66);
  WebDAV `Mkdir` over a regular file fails (#67); `MountManager` is safe
  for concurrent use (#69).
- go.mod requires go1.26.11 (GO-2026-6809, GO-2026-6859). See
  [CHANGELOG.md](CHANGELOG.md).

### v0.1.5 — 2026-10-02

- A path of `//` is the root in every driver: it normalised to `""`, which
  S3 could turn into the bucket root and Google Drive panicked on (#41).
  `joinPath("//", …)` no longer doubles the separator.
- Every driver names the root `""`; FTP, SFTP and WebDAV said `/`.
- The nightly fuzz explorer runs. See [CHANGELOG.md](CHANGELOG.md).

Recent commits (most recent first; see [CHANGELOG.md](CHANGELOG.md) for
the curated history):

```
2026-05-03 -------- feat(transport): CountingConn — net.Conn byte/op counters for FTP/SFTP/SMB
2026-05-03 -------- feat(stats): WebDAV + S3 wrap their http.Client with CountingTransport
2026-05-03 -------- feat(thumbnails): GDrive thumbnailLink + OneDrive /thumbnails endpoint
2026-05-01 61771fc feat(transport): per-mount HTTP byte counters via CountingTransport
2026-05-01 ef6a67e docs: add MIT LICENSE file
2026-04-22 4ba9364 ci: add pre-commit hook (gofmt -s + go vet)
2026-04-21 57a58f7 networkfs_mount: surface classified error messages to callers
2026-04-21 51c23c4 Bump golangci-lint to v2.11.4 and restrict staticcheck to SA* bugs
2026-04-21 96579ef Merge README: upstream structure + my-work sections (TUI/examples/test-server)
2026-04-20 a199fdc Add unit tests for gdrive / s3 / onedrive pure functions
2026-04-20 84dc653 Port build infra / docs / examples / cmd/tui / test-server from my-work
2026-04-20 64b103a Port SFTP / SMB / WebDAV / Dropbox tests to upstream drivers
2026-04-20 ef52423 feat(cmd): add networkfs cgo dispatcher entrypoint
2026-04-20 39e6bd4 feat(onedrive): add OneDrive driver via Microsoft Graph
2026-04-20 48adb84 feat(s3): add S3 driver via MinIO client
2026-04-20 2f2c51a feat(gdrive): add Google Drive driver via Drive v3 REST API
2026-04-20 0ebd149 feat(dropbox): add Dropbox driver
2026-04-20 7dbbc6b feat(webdav): add WebDAV driver
2026-04-20 1654dd2 feat(sftp): add SFTP driver
2026-04-20 f1b6571 feat(smb): add SMB driver
2026-04-18 089355c Restructure for separate minimal libraries
2026-04-18 c4c6771 Initial commit: go-networkfs mono repo structure
```

## License

MIT. See [LICENSE](LICENSE) for the project license. Every direct
and transitive dep is permissive — MIT / BSD-2 / BSD-3 / ISC /
Apache-2.0 / weak-copyleft MPL-2.0; no GPL anywhere.

## Building and testing

[`chore`](https://github.com/antimatter-studios/chore) is the only entry
point — there is no Makefile, and CI runs these same tasks:

```bash
brew install antimatter-studios/tap/chore    # or: go install github.com/antimatter-studios/chore@latest
chore --list
```

| Task | What it does |
|---|---|
| `chore test:unit` | The tests that need no server and no container — runs anywhere, on anything. |
| `chore test:native` | The same suite with the race detector and a coverage profile, still no containers. CI's `test (ubuntu-latest)` / `test (macos-latest)`. |
| `chore test` | **Everything CI runs**: eleven server containers, every driver's tagged integration tests and the C ABI harnesses, all inside containers. Needs Docker and nothing else — no Go toolchain, no C compiler. |
| `chore test:integration` | The same full run on this host's toolchain, without the runner container — the edit-run loop. |
| `chore test:ci` | The suite against servers that are ALREADY up; what runs inside the runner container. |
| `chore test:smb` | The SMB driver against a throwaway Samba container. |
| `chore test:s3` | The S3 driver against a throwaway [stupid-simple-s3][sss3] — the pinned binary, so **no Docker**. |
| `chore test:secretservice` | The Secret Service credential store against a real GNOME Keyring on a private bus. Linux only; needs `gnome-keyring`, `dbus` and `libsecret-tools`, and fails without them. |
| `chore test:cabi` | The C ABI harnesses (C programs linking the shipped archives) against real servers. |
| `chore servers:up`, `servers:down`, `servers:status`, `servers:env` | The test servers by hand: `chore servers:up -- samba` for one, no arguments for all eleven, `-- s3-native` for the daemonless S3 server. |
| `chore test:scripts` | The shell guards in `scripts/tests`: the contracts no Go test can reach. |
| `chore lint`, `chore vet`, `chore vulncheck` | The gates, exactly as CI runs them. |
| `chore siblings` | Clone or update the pinned `rust-fs-core` checkout whose scripts the tiers and checks run in place. |
| `chore tools` | Install the newest golangci-lint release, verified against its published checksums, and the pinned govulncheck into `tmp/bin`. |
| `chore tidy`, `chore deps`, `chore deps:verify` | Module housekeeping. |
| `chore archives` | The nine c-archives (darwin, for the macOS consumer) into `dist/`; `chore artifact` prints that directory. |
| `chore archives:host` | The same nine built for THIS host — what the `c-archive builds` job checks. |
| `chore tui` | `build/networkfs`, the TUI binary. |
| `chore bench` | Upload, list and Stat benchmarks against the embedded FTP server, in about ten seconds. `chore bench -- -benchtime=1x` runs each once. Results are printed and kept in `tmp/logs/bench.log`; the recorded baseline is in [docs/ROADMAP.md](docs/ROADMAP.md) §14. |
| `chore coverage:html` | Open an HTML report for the last coverage profile. |
| `chore clean` | Remove `build/`, `dist/`, `tmp/` and `coverage.out`. |

**Output is quiet by default.** A test task prints one verdict line and
the path of the log holding the whole run (`tmp/logs/<tier>.log`); a
failure prints one line naming that log and the status the command
exited with, and `OUTPUT_BUDGET_FAIL_TAIL=40` puts the tail of the log
back for a person at a terminal. `chore test -- --verbose` (or
`OUTPUT_BUDGET_VERBOSE=1`) streams everything as it happens. Each tier
also carries an output budget — a run that passes but prints more than
its measured budget fails with status 65 — and the measured table is at
the top of [chores.yml](chores.yml).

The runner and the wrapper that do this are **`rust-fs-core`'s**
`scripts/tier.sh` and `scripts/output-budget.sh`, run in place from a
pinned sibling checkout of [rust-fs-core][core] at `../rust-fs-core`, and
there is **no copy of either in this repository**. `chore siblings` clones
or updates the one checkout beside the main tree, and links it beside a
worktree, so every checkout runs the same copy at the pinned version.

[core]: https://github.com/antimatter-studios/rust-fs-core

`chore archives` produces:

```
dist/libftp.a       libsftp.a       libsmb.a        libdropbox.a
dist/libwebdav.a    libgdrive.a     libs3.a         libonedrive.a
dist/libnetworkfs.a   <- combined dispatcher (every driver registered)
```

Each archive ships a generated header file (`dist/lib<name>.h`)
declaring the C entrypoints. `chore artifact` prints the absolute path
of `dist/` — it is a DIRECTORY, not a file, because one build produces
eighteen of them, and a consumer copies the contents.

A version tag attaches the same nine archives and headers, prebuilt, to its
[GitHub release](https://github.com/antimatter-studios/go-networkfs/releases),
where `<name>` is `networkfs` or a driver:

| Platform | Archive | Header |
|---|---|---|
| macOS 12 or later, Intel and Apple silicon | `lib<name>-darwin-universal.a` | `lib<name>-darwin-universal.h` |
| Linux x86-64 (glibc) | `lib<name>-linux-amd64.a` | `lib<name>-linux-amd64.h` |
| Linux arm64 (glibc) | `lib<name>-linux-arm64.a` | `lib<name>-linux-arm64.h` |
| Windows x86-64 (MinGW-w64) | `lib<name>-windows-amd64.a` | `lib<name>-windows-amd64.h` |

The same release carries `libnetworkfs`, which holds every driver, for mobile:

| File | Contents | Runs on |
|---|---|---|
| `networkfs.xcframework.zip` | a static library for `ios-arm64`, `ios-arm64-simulator` and `ios-x86_64-simulator`, with the header and a `NetworkFS` module map | iOS 15 or later |
| `networkfs.aar` | `libnetworkfs.so` for `arm64-v8a`, `armeabi-v7a` and `x86_64`, each with its header | Android 7 (API 24) or later |

- **iOS:** unzip the framework and add it to the target. From Swift,
  `import NetworkFS`; the module map links the system libraries it needs. From
  C, include `libnetworkfs.h` and link `CoreFoundation`, `Security` and
  `-lresolv`. The two simulator slices are one file of two architectures, in
  `ios-arm64_x86_64-simulator`, because that is the only way an `.xcframework`
  holds them.
- **Android:** the archive is a [Prefab](https://google.github.io/prefab/)
  package for native code. With `buildFeatures { prefab true }`, CMake finds it
  by `find_package(networkfs REQUIRED CONFIG)` and links
  `networkfs::networkfs`. It has no Java or Kotlin classes.

A release holds all 72 archives and headers and both mobile files, or is not
published. `chore release:build -- <platform>` builds one platform's into
`build/release/`. `chore release:mobile -- ios` (on a Mac with Xcode) or
`-- android` (with `ANDROID_NDK_HOME` set) builds a mobile file into
`build/mobile/`, and `chore test:mobile` with the same argument links a small
C program against every slice or ABI in it.

`networkfs_mount` return codes: `0` success, `1` unknown driver type,
`2` mount failed, `-1` invalid JSON. `networkfs_get_stats` returns
zero counters for drivers that don't implement `StatsProvider`.

A `char**` parameter may be `NULL` when the caller does not want the string;
the return code is the same. The one exception is `out_json` of `list_next`,
whose entries would be lost: `NULL` there returns `1`.

### Streaming file transfers

`openfile` and `writefile` hold a whole file in memory, twice over while it
crosses the boundary. `openfile` reads at most 64 MiB (`api.MaxReadFileSize`):
a larger file fails with a bounded error rather than exhausting memory. For a
file of any real size, open a transfer and move it through a buffer of your
own:

```c
int networkfs_open_read (int mount_id, const char* path, int64_t* handle, char** err);
int networkfs_read      (int64_t handle, char* buf, size_t size, size_t* len, char** err);
int networkfs_read_at   (int64_t handle, int64_t offset, char* buf, size_t size, size_t* len, char** err);
int networkfs_open_write(int mount_id, const char* path, int64_t* handle, char** err);
int networkfs_write     (int64_t handle, char* data, size_t size, char** err);
int networkfs_commit    (int64_t handle, char** err);
int networkfs_abort     (int64_t handle, char** err);
int networkfs_close     (int64_t handle, char** err);
```

Every driver archive exports the same eight under its own prefix
(`ftp_open_read` and so on). `err` may be `NULL`; when it is not, a failing
call sets it to a message to free with `networkfs_free`.

- `read` returns `0` with `*len` bytes (possibly fewer than asked, never
  more than 256 KiB), `2` once the whole file has been delivered, or `1`.
  **Only `2` means the file is complete.** After a `1`, what arrived is a
  prefix, and every later read of the handle fails too.
- `read_at` reads up to `size` bytes of an open download starting at
  `offset` into `buf`, without moving the sequential read position. It
  returns `0` with `*len` bytes (possibly fewer when the range reaches the
  end), `1` for a failure or invalid argument, `2` when no bytes remain
  (`offset` is at or past the end of the file), or `3` when the mount's
  driver has no random-access capability. The handle stays open until
  `close`.
- `write` accepts all of the buffer or returns `1`. After a `1` the upload
  cannot be published: `commit` abandons it and returns `1`.
- `commit` publishes an upload and releases the handle, whatever it returns.
  Only `0` means the file was written. FTP, SFTP and SMB write straight into
  the remote file, starting at `open_write`, so after a `1` from one of them
  the remote path may hold a truncated file, and what it held before is gone.
- `abort` publishes nothing and releases the handle: `0` when the remote file
  is untouched, `2` when it may be partly written. S3, Dropbox, Google Drive,
  OneDrive and WebDAV stage an upload until `commit`, so aborting one leaves
  the remote file as it was; staging past a few MiB uses a temporary file.
  FTP, SFTP and SMB send bytes as they are written, so aborting one of those
  returns `2`.
- `close` ends a download. It refuses an upload, which must be committed or
  aborted.
- A handle runs one call at a time. `abort` and `close` wait for a call
  already running on it, so they cannot cut short a read or write that is
  stuck on the network.
- An FTP mount uses at most `pool_size` connections in total (default five),
  even when the server's name has several addresses. Every open transfer that
  has started holds one, and other calls on the mount wait for one to come
  free. Idle pooled connections are kept alive every `keepalive_interval`
  (default 30s) with `PWD`, the equivalent of `NOOP` the client library
  exposes; a connection whose keepalive is rejected is closed and dropped.
  Unmounting fails those waiting calls, and an upload that was still waiting
  is never started.
- Unmounting a mount, or mounting its ID again, waits for the call in
  progress on its transfers and then abandons them: nothing is committed, and
  later calls say the mount was unmounted. Still release the handle, with
  `close` or `abort`. In a per-driver archive other than WebDAV's, which
  holds one connection, any mount or unmount ends every open transfer, a
  transfer opens only on the mounted ID, and mounting a second ID is refused
  until the live one is unmounted. A mount refused for its config alone ends
  nothing.

In Go the same transfers are `MountManager.OpenReader` and `OpenWriter`.

#### Conditional streaming uploads

`writefile_if` takes the whole file in one buffer too. The unified and WebDAV
archives also open an upload that replaces the file only if it is still at a
[revision](#revisions-and-conditional-mutations):

```c
int networkfs_open_write_if(int mount_id, const char* path, const char* revision,
                            int64_t* handle, char** err);
int networkfs_commit_if    (int64_t handle, char** new_revision, char** err);
```

and `webdav_open_write_if` and `webdav_commit_if`. Both return the
conditional exports' statuses (`0`, `1`, `2` conflict, `3` unsupported).

- `open_write_if` takes `writefile_if`'s revision: empty or `NULL` uploads only
  if nothing is at `path`. `3` means the mount cannot enforce the condition, so
  nothing was opened.
- Write it with `write` and abandon it with `abort`. Nothing reaches the target
  before the commit, so an abort returns `0`.
- `commit_if` publishes under the condition and releases the handle: `0` written,
  `2` the file moved on and nothing was changed, `1` failure. `*new_revision` is
  as `writefile_if_revision` describes it, and `NULL` on any non-zero return.
- `commit_if` refuses an upload opened without a condition, which stays open.
  `commit` publishes a conditional upload under its condition too, but reports a
  conflict only as `1`.

In Go these are `MountManager.OpenWriterIfMatch` and
`Transfer.CommitRevision`.

### Paged directory listings

`listdir` and `ListDir` return a directory whole. A remote store can hold any
number of entries, so a listing can be taken in pieces instead.

In C, every archive exports, under its own prefix:

```c
int networkfs_open_list (int mount_id, const char* path, int64_t* handle, char** err);
int networkfs_list_next (int64_t handle, int limit, char** out_json, char** err);
int networkfs_close_list(int64_t handle, char** err);
```

`list_next` returns `0` with a non-empty JSON array of at most `limit`
entries (never more than 1000; a `limit` below 1 means 1000), `2` once every
entry has been returned, or `1`. **Only `2` means the directory was listed
whole.** A path that cannot be listed is reported by the first `list_next`.
Free `*out_json` with `networkfs_free`, and release the handle with
`close_list`, which requests no further page. Unmounting, or mounting the ID
again, ends the listings open on it, as it does
[transfers](#streaming-file-transfers).

In Go, `api.ListDirFunc` calls a function for each entry,
`MountManager.OpenListing` pulls them in batches, and `pkg/fsutil` iterates:

```go
for entry, err := range fsutil.Entries(ctx, driver, "/logs") { ... }
for info, err := range fsutil.WalkSeq(ctx, driver, "/") { ... }
for path, err := range fsutil.GlobSeq(ctx, driver, "/", "**/*.log") { ... }
```

- **Order** is the backend's. S3 merges objects and common prefixes into key
  order.
- **Duplicates:** S3 reports a name that is both a file and a directory once,
  as the file. Google Drive allows several files of one name, and each is
  reported.
- **Cancellation:** a non-nil return from the callback, breaking out of an
  iterator, or `close_list` requests no further page. `ctx` is checked before
  each request; a request already sent runs to its end.
- **Errors** come after the entries that preceded them. A walk reports a
  directory it could not list, whole or in part, and carries on with its
  siblings if the callback allows it. `GlobSeq` yields such a failure, where
  `Glob` passes over it.
- **Memory:** S3, Google Drive, OneDrive, Dropbox and SMB hold one page of a
  directory at a time (`api.DirStreamer`), and WebDAV one entry of the answer
  it is reading, so a walk holds that for each level it is in. FTP and SFTP
  list a directory whole before the first entry.
- **WebDAV keeps its request open** while entries are taken, so a server that
  gives up on a slow reader ends the listing with an error.

### Revisions and conditional mutations

A client that edits a remote file other clients can also edit needs the
server to refuse its change when the file moved on since it looked. Stat
and listdir report each entry's `revision`: the server's opaque
identifier for that state of the file (for WebDAV, its entity tag,
quotes and any `W/` prefix included). It is omitted when the driver
reports none. Treat it as an opaque string: store it and hand it back
exactly as received; never parse it or build one from size and time,
since two states with the same size and modification time can have
different revisions.

To decide whether a file changed, compare two revisions with
`networkfs_same_revision` (or `webdav_same_revision`; `api.SameRevision`
in Go), never with `strcmp`. One state can be reported as two different
strings: Apache marks a file's entity tag weak while the file was
modified within the last second, so a file nobody touches reports
`W/"7-66055e976a900"` straight after a write and `"7-66055e976a900"` a
second later. The comparison is RFC 9110's weak comparison for entity
tags -- the same one the server applies to a conditional mutation --
and exact for anything else. It returns `1` for the same state and `0`
otherwise, and an empty or `NULL` revision is never the same as
anything, since it names no state.

```c
int networkfs_same_revision(const char* a, const char* b);
```

```c
int networkfs_writefile_if(int mount_id, const char* path, ByteSlice data,
                           const char* revision);
int networkfs_writefile_if_revision(int mount_id, const char* path, ByteSlice data,
                                    const char* revision, char** new_revision);
int networkfs_remove_if(int mount_id, const char* path, const char* revision);
int networkfs_rename_if(int mount_id, const char* old_path, const char* new_path,
                        const char* old_revision, const char* new_revision);
```

The WebDAV archive exports the same four as `webdav_writefile_if`,
`webdav_writefile_if_revision`, `webdav_remove_if` and `webdav_rename_if`. The caller owns every string
it passes; nothing is kept after the call returns, and `NULL` is the
same as `""`.

- `writefile_if` replaces `path` only if it is at `revision`. An empty
  revision creates the file only if nothing is at `path`.
- `writefile_if_revision` is `writefile_if` that, on success, sets
  `*new_revision` to the revision of the state it wrote: the one to pass
  to the next conditional write. Free it with `networkfs_free` (or
  `webdav_free`). It is `NULL` on any non-zero return, and `new_revision`
  may itself be `NULL`.
- `remove_if` removes `path` (a directory with its contents) only if it
  is at `revision`, which may not be empty.
- `rename_if` moves `old_path` only if it is at `old_revision`, which may
  not be empty. An empty `new_revision` requires `new_path` to be free;
  otherwise `new_path` must be at `new_revision` and is replaced.

Each returns `0` success; `1` failure (bad arguments, an unmounted ID, a
transport or server error); `2` precondition conflict, where another
client changed, replaced, created or removed the file and nothing at
the named paths was changed; `3` the driver cannot have the condition
enforced by its server, so nothing was sent; `4` the call's deadline
passed, and the server may have applied the change or still may, so read
the file again as after a conflict. None of them falls back to
the unconditional operation.

The server enforces the condition while it applies the change, so no
check-then-write window exists. For WebDAV the revision goes back in an
RFC 4918 `If` header, one tagged list per resource, and a save is still
an upload to a temporary resource followed by a `MOVE`, conditioned on
the target, so a refused save leaves the target and its directory as
they were. A server that cannot evaluate an entity tag in an `If` header
(`golang.org/x/net/webdav` is one) refuses every conditional operation
with a conflict; it does not perform them unconditionally. A save
conditioned on a file another client removed is a conflict too, whether
the server answers `412` or, as sabre/dav does, `404`. The revision of
the resource a remove or rename names is also sent as `If-Match` when it
is a strong tag, because a server may ignore an entity tag in an `If`
header: lighttpd 1.4.85 does for a directory, and honours `If-Match`
there. The same lighttpd refuses every condition on a `MOVE`
destination, so on it a conditional save over an existing file and a
replacing rename always report a conflict. A server that ignores both
headers cannot be told apart from one that honours them. WebDAV is the
only driver that supports these today; every
other driver returns `3`. In Go, the same operations are
`api.WriteFileIfMatch`, `api.WriteFileIfMatchRevision`,
`api.RemoveIfMatch` and `api.RenameIfMatch`, which return
`api.ErrPreconditionFailed` and `api.ErrConditionNotSupported`.

Carry the revision a conditional write returns into the next one; never
stat the file after a write to learn it. Another client's save can land
between the write and the stat, the stat then reports *that* save's
revision, and a write made at it replaces the other client's edit
without a conflict. Neither a WebDAV `PUT` nor a `MOVE` reports the
revision it created (Apache answers both without an `ETag`), and RFC
4918 lets a server give a `MOVE` destination a new entity tag. So the
driver stats the save's private temporary upload for its tag before the
`MOVE`, and afterwards asks the server, with a `HEAD` carrying
`If-None-Match`, whether the target is at that tag. Only a `304` returns
the tag, or a `412`, which is how sabre/dav answers a matching `HEAD`; the revision returned is never one the target reported. When
the server does not confirm it -- it gave the destination a new tag,
another client saved straight after, or it ignores the header -- the
write still succeeded, `*new_revision` is `NULL` (`""` in Go), and what
is on the server now is unknown: read the file again and reconcile, as
after a conflict. Passing that empty revision to the next write asks for
an absent file, so it is refused rather than taken for a known state.

In a Swift package, drop the `.a` and `.h` into a binary target and
declare a bridging header:

```swift
.binaryTarget(name: "Networkfs", path: "Frameworks/libnetworkfs.xcframework"),
```

### Embedding in Go

```go
import (
    "context"

    "github.com/antimatter-studios/go-networkfs/ftp" // 1 = FTP
    "github.com/antimatter-studios/go-networkfs/pkg/api"
)

driver, _ := api.GetDriver(ftp.DriverTypeID) // 1 = FTP
ctx := context.Background()
_ = driver.Mount(ctx, map[string]string{
    "host": "ftp.example.com",
    "user": "admin",
    "pass": "secret",
})
defer driver.Unmount(ctx)

info, _ := driver.Stat(ctx, "/readme.txt")
entries, _ := driver.ListDir(ctx, "/")
_, _ = info, entries
```

The snippet is the compiled `ExampleDriver_embedding` in
[pkg/api/example_test.go](pkg/api/example_test.go), so an interface change
breaks the test before the README drifts.

Three runnable examples under [examples/](examples) — `list`, `upload`,
`walk`.

### Supplying credentials

A credential in the config map is a plain string for as long as the map
lives. Supply it as an `api.Secret` instead, under the same config key, and
wipe it when the mount returns:

```go
secrets, err := api.LoadSecrets(ctx, store, map[string]string{"pass": "work-ftp"})
if err != nil {
    return err
}
defer secrets.Zero()
err = api.MountWithSecrets(ctx, driver, map[string]string{
    "host": "ftp.example.com",
    "user": "admin",
}, secrets)
```

`store` is the host's own credential store behind the one-method
`api.SecretStore` interface. A host without one builds `api.Secrets` from
`api.NewMemorySecret(bytes)`. Every driver works this way, and a plain config
map still does. A key in both places, or an empty or wiped secret, is refused
with `api.ErrInvalidSecret` before the driver is called.

On Linux, `pkg/secretservice` is such a store. It keeps secrets in the
desktop's Secret Service, and is tested against GNOME Keyring:

```go
store, err := secretservice.Open(ctx, "my-app")
if err != nil {
    return err
}
defer store.Close()
err = store.StoreSecret(ctx, "work-ftp", password)   // once; DeleteSecret removes it
```

It needs a session bus and an unlocked default keyring. It never prompts: a
locked keyring is `secretservice.ErrLocked`, and an unknown name is
`secretservice.ErrNotFound`. `secret-tool lookup service my-app username
work-ftp` finds the same secret.

Limitations: values travel over the session bus in the API's `plain` mode, so
they rely on the local D-Bus socket being private to the user; a locked keyring
is reported rather than unlocked; KWallet is not tested; and only Linux is
supported (macOS Keychain, Android Keystore and Windows DPAPI backends are not
included). See `pkg/secretservice` for the package contract.

On the C ABI, `networkfs_mount_secrets` (and `ftp_mount_secrets` and so on)
takes the credentials apart from the JSON:

```c
char *keys[]   = {"pass"};
char *values[] = {password};   /* NUL-terminated, in memory you can write to */
int rc = networkfs_mount_secrets(1, 1, "{\"host\":\"ftp.example.com\",\"user\":\"admin\"}",
                                 keys, values, 1, &err);
explicit_bzero(password, strlen(password));   /* memset_s or SecureZeroMemory elsewhere */
```

- The caller owns the arrays and the strings. They are only read, and only
  until the call returns, so wipe the values then, whatever it returned.
- It returns what `mount` returns, and `-1` also for unusable secrets: a
  missing array, key or value, an empty value, a key given twice or also
  present in the JSON.
- These mount exports return no secret, and the library's own messages do not
  contain one; the explicit `*_get_refresh_token` export is the exception. A
  driver's message may name the user, or repeat what a server said.

`api.MemorySecret.RevealInto(dst)` — or `api.RevealInto(secret, dst)` for any
`api.Secret` — copies a credential into a byte slice the caller owns and can
wipe after use, without returning another immutable Go string. `Reveal`
continues to return a Go string. On the C ABI, each archive's `_free` and
`networkfs_free` overwrite a returned string's bytes with zero before freeing
it, including the refresh token from `*_get_refresh_token`.

**What wiping does not cover.** `Zero` overwrites the secret's own bytes. The
drivers' protocol libraries take Go strings, which cannot be overwritten, and
hold them while the mount lives, some of them to reconnect. A buffer filled
by `RevealInto` is the caller's to wipe, but converting it to a Go string and
handing that to a driver creates another immutable copy. Copies can therefore
stay in memory until the garbage collector reuses it, and may reach a crash
dump or swap. Secrets reduce how many copies exist and for how long; they do
not remove every one.

### Embedding in Swift / macOS / iOS via cgo

Per-driver archive — link only what you need:

```bash
go build -buildmode=c-archive -o libftp.a ./ftp/cmd/ftp
```

```c
int  ftp_mount(int mount_id, const char* config_json);
int  ftp_mount_secrets(int mount_id, const char* config_json, char** keys, char** values,
                       size_t count, char** err);  /* see "Supplying credentials" */
int  ftp_unmount(int mount_id);
int  ftp_stat(int mount_id, const char* path, char** out_json);
int  ftp_listdir(int mount_id, const char* path, char** out_json);
int  ftp_openfile(int mount_id, const char* path, ByteSlice* out);
int  ftp_writefile(int mount_id, const char* path, ByteSlice data);
/* ftp_open_read, _read, _read_at, _open_write, _write, _commit, _abort, _close:
   see "Streaming file transfers"; ftp_open_list, _list_next, _close_list:
   see "Paged directory listings" */
int  ftp_mkdir(int mount_id, const char* path);
int  ftp_remove(int mount_id, const char* path);
int  ftp_rename(int mount_id, const char* old_path, const char* new_path);
int  ftp_get_stats(int mount_id, char** out_json);
void ftp_free(char* ptr);
```

Swap `ftp` for `sftp`, `smb`, `dropbox`, `webdav`, `gdrive`, `s3`, or
`onedrive` — same symbol shape per driver. An archive also exports the
optional capabilities its driver implements, and only those:

| Export | Archives |
|---|---|
| `_checksum` | `ftp`, `dropbox`, `s3` |
| `_readlink`, `_symlink`, `_statfs` | `sftp` |
| `_rename_over` | `sftp`, `webdav` |
| `_get_thumbnail` | `dropbox`, `gdrive`, `onedrive` |
| `_get_refresh_token` | `onedrive` |
| `_writefile_if` and the other conditional exports | `webdav` |

Each has the signature of its `networkfs_*` counterpart below, and what it
returns is freed with the archive's own `_free`.

Combined dispatcher — one archive routes to any driver by `driver_type`:

```bash
go build -buildmode=c-archive -o libnetworkfs.a ./cmd/networkfs
```

```c
int  networkfs_mount(int mount_id, int driver_type, const char* config_json, char** out_err);
int  networkfs_mount_secrets(int mount_id, int driver_type, const char* config_json,
                             char** keys, char** values, size_t count, char** out_err);
int  networkfs_unmount(int mount_id);
int  networkfs_stat(int mount_id, const char* path, char** out_json);
int  networkfs_listdir(int mount_id, const char* path, char** out_json);
int  networkfs_openfile(int mount_id, const char* path, ByteSlice* out);
int  networkfs_writefile(int mount_id, const char* path, ByteSlice data);
/* networkfs_open_read, _read, _read_at, _open_write, _write, _commit, _abort, _close:
   see "Streaming file transfers"; networkfs_open_list, _list_next,
   _close_list: see "Paged directory listings" */
int  networkfs_mkdir(int mount_id, const char* path);
int  networkfs_remove(int mount_id, const char* path);
int  networkfs_rename(int mount_id, const char* old_path, const char* new_path);
int  networkfs_readlink(int mount_id, const char* path, char** out_target, char** out_err);
int  networkfs_symlink(int mount_id, const char* target, const char* link_path, char** out_err);
int  networkfs_statfs(int mount_id, const char* path, char** out_json);
int  networkfs_rename_over(int mount_id, const char* old_path, const char* new_path,
                           char** out_err);
int  networkfs_get_thumbnail(int mount_id, const char* path, int size_px, ByteSlice* out,
                             char** out_err);
int  networkfs_get_stats(int32_t mount_id, char** out_json);
int  networkfs_get_refresh_token(int mount_id, char** out_refresh_token, char** out_err);
int  networkfs_drivers(char** out_json);
char* networkfs_version(void);
void networkfs_free(char* ptr);   /* zeroes the string's bytes before free */
```

`networkfs_mount` return codes: `0` success, `1` unknown driver type,
`2` mount failed, `-1` invalid JSON. `networkfs_get_stats` returns
zero counters for drivers that don't implement `StatsProvider`.

`networkfs_get_refresh_token` writes the provider's current refresh token to
`*out_refresh_token` (free it with `networkfs_free`). It returns `0` success,
`1` when the mount is missing or no token pointer was given, and `2` when the
driver does not implement `RefreshTokenProvider` (only OneDrive does today).
On failure `*out_refresh_token` is `NULL`.

`networkfs_readlink` writes the target stored in the symbolic link at
`path` to `*out_target` (free it with `networkfs_free`), and
`networkfs_rename_over` moves `old_path` to `new_path`, replacing an
existing target atomically. It returns `2` without changing anything when
the driver cannot guarantee atomic replacement, and never emulates it with
remove-then-rename.

`networkfs_symlink` creates `link_path` pointing at `target`; the target
is stored verbatim. Both return `0` success, `1` failure (unmounted ID or
a server error), `2` when the driver does not implement `Readlinker` /
`Symlinker` (nothing was sent and nothing was created), or `4` when the
context deadline expired. On a non-zero return, `*out_target` is `NULL`
and `*out_err` is a message to free with `networkfs_free`. SFTP implements
both capabilities; every other driver returns `2`.

`networkfs_statfs` writes `{"total":…,"free":…,"used":…,"available":…}`
(in bytes) to `*out_json` (free it with `networkfs_free`). It returns `0`
success, `1` failure (an unmounted ID or a server error), `2` when the
driver does not implement `StatFSer` (nothing was sent), or `4` when the
context deadline expired. On a non-zero return, `*out_json` is a message
to free with `networkfs_free`. SFTP implements `StatFSer`; every other
driver returns `2`.

In a Swift package, drop the `.a` and `.h` into a binary target and
declare a bridging header:

```swift
.binaryTarget(name: "Networkfs", path: "Frameworks/libnetworkfs.xcframework"),
```

## TUI file browser

A Bubble Tea TUI in [cmd/tui](cmd/tui) for interactive smoke-testing:

```bash
chore tui
./build/networkfs                            # interactive driver picker
./build/networkfs --account docker-ftp       # pre-configured (.env.yaml)
./build/networkfs --account docker-ftp /path # non-interactive listing
```

Driver enumeration is dynamic (whatever's registered at link time).
File previews render text inline and emit Kitty / iTerm2 inline-image
escapes when the terminal advertises support; tmux passthrough
(`set -s allow-passthrough on`) is detected via `$TMUX`.

## Test server

[test-server/](test-server) ships a docker-compose harness with FTP /
SFTP / WebDAV / SMB plus fixture data:

```bash
cd test-server && docker compose up -d
```

Default credentials (`testuser` / `testpass`) come from build args in
[test-server/docker-compose.yml](test-server/docker-compose.yml) —
override with `TEST_USER=...` / `TEST_PASSWORD=...`. The matching TUI
presets are in [test-server/.env.yaml](test-server/.env.yaml):

```bash
../build/networkfs --account docker-ftp
../build/networkfs --account docker-sftp
../build/networkfs --account docker-webdav
../build/networkfs --account docker-smb
```

Dropbox / GDrive / OneDrive aren't in the test server (none can be
self-hosted in a way that matches their real API surface). Their
end-to-end integration tests live behind `//go:build <name>_integration`
tags and require real credentials.

S3 is self-hostable and so is not in that list: `chore test:s3` runs the
tests against a real [stupid-simple-s3][sss3] with no Docker and no
credentials. What it does not cover is noted in
[docs/DRIVERS.md](docs/DRIVERS.md#s3-test-server).

## Architecture

```
pkg/api/              - Shared Driver interface + MountManager + errors
pkg/api/cgo/          - Pure-Go cgo helpers (JSON marshal/unmarshal)
pkg/api/transport.go  - CountingTransport + MountStats + StatsProvider
pkg/fsutil/           - Walk, Glob and their streaming forms, over api.Driver
cmd/networkfs/        - Combined dispatcher       -> libnetworkfs.a
cmd/tui/              - Bubble Tea file browser   -> build/networkfs
ftp/      ftp/cmd/ftp/           - FTP driver     -> libftp.a
sftp/     sftp/cmd/sftp/         - SFTP driver    -> libsftp.a
smb/      smb/cmd/smb/           - SMB driver     -> libsmb.a
dropbox/  dropbox/cmd/dropbox/   - Dropbox driver -> libdropbox.a
webdav/   webdav/cmd/webdav/     - WebDAV driver  -> libwebdav.a
gdrive/   gdrive/cmd/gdrive/     - GDrive driver  -> libgdrive.a
s3/       s3/cmd/s3/             - S3 driver      -> libs3.a
onedrive/ onedrive/cmd/onedrive/ - OneDrive driver -> libonedrive.a
examples/                        - Runnable Go examples (list/upload/walk)
hack/genabi/                     - Generator of the per-driver C wrappers
test-server/                     - docker-compose FTP/SFTP/WebDAV/SMB harness
docs/                            - ROADMAP, DRIVERS, plan notes
```

### The C wrappers are generated

`hack/genabi` writes every non-test Go file in the eight
`<driver>/cmd/<driver>/` directories, and each carries a
`Code generated ... DO NOT EDIT.` marker. Change its input, never its output:

- `hack/genabi/templates/` holds one template per file. An export added
  there reaches all eight drivers.
- `hack/genabi/drivers.go` is the per-driver spec: names, the documented
  config, and the capabilities whose exports a driver has. A test fails if
  a driver implements a capability its archive does not export.

```bash
chore generate          # write the wrappers
chore check:generated   # fail if they differ; `chore lint` and CI run it
```

The combined archive's wrapper, `cmd/networkfs/`, takes a driver type per
call and is written by hand.

### Why the cgo helpers are repeated per-main

Each archive's `main.go` has its own copy of the cgo bridge helpers
(`stringFromC`, `jsonToC`, `setOutBytes`, etc.). When those helpers
live in a separate Go package and their signatures mention `*C.char`,
the `C.char` becomes a package-scoped named type that is not
assignable to `*C.char` in another package's `main`. The cross-package
type identity breaks the build.

`pkg/api/cgo/` therefore exposes only pure-Go helpers (JSON
serialisation, success/error result shapes) that the mains can safely
call. Anything involving `*C.char` — string conversion, byte-slice
pointers, free — stays in each main, where the generator writes it.

## Embedding via cgo (host integration)

Vendor as a git submodule (or vendor directly — both work):

```bash
git submodule add https://github.com/antimatter-studios/go-networkfs.git vendor/go-networkfs
```

Then build the archives there and copy what the build leaves behind:

```bash
cd vendor/go-networkfs
chore archives
cp "$(chore artifact)"/* /path/to/your/app/lib/
```

`chore archives` cross-builds for macOS (`GOOS=darwin`) with cgo, so it
needs a C toolchain that targets macOS. It writes one archive and header per
driver (`ftp sftp smb dropbox webdav gdrive s3 onedrive`) and the
combined `libnetworkfs.a` into `dist/`. The output directory is fixed;
`chore artifact` prints its absolute path. Two flags change the build:

- `--no-combined` skips the combined archive.
- `--debug` keeps symbols and DWARF info for debugging from the host
  side.

Run `chore clean` before building with different flags: archives left in
`dist/` by an earlier build can otherwise be taken as up to date.

## CI

Every job runs a chore task, so a green local run and a green CI run are
the same evidence:

| Job | Runs |
|---|---|
| `checks (lint, govulncheck, c-archive, test)` | `chore lint` (gofmt -s + the newest golangci-lint + `check:generated`), `chore vulncheck`, `chore deps:verify`, `chore vet`, `chore test:scripts`, `chore test:native`, `chore test:secretservice`, `chore archives:host`, `chore tui` |
| `test (macos-latest)` | `chore deps:verify`, `chore vet`, `chore test:scripts`, `chore test:native`, `chore archives:host`, `chore tui` |
| `integration (containerised)` | `chore test` — eleven servers, every tagged integration test, the C ABI harnesses, and the coverage profile that includes them |

The one required check is `ci-ok`, which needs every job above; a job added
here goes into its `needs:` too, and `chore lint` fails until it does.

The git guards are github-guard's, installed per clone into `.git/hooks` with
`~/.claude/skills/github-guard/install.sh .`: `gofmt` and `go vet` before a
commit, `go test` before a push, no merge commits, and the changelog check on a
version tag. Nothing hook-like is committed to this repository: a hooks
directory in the working tree runs whatever the last merged change put there,
while `.git/hooks` is per clone and no commit can reach it.

## Docs

- [docs/ROADMAP.md](docs/ROADMAP.md) — prioritised plan of what's next
- [docs/DRIVERS.md](docs/DRIVERS.md) — how to write a new driver, and how to
  authenticate Google Drive, S3 and OneDrive
- [CHANGELOG.md](CHANGELOG.md) — notable changes
