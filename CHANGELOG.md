# Changelog

All notable changes to this project are documented here. Dates are
ISO-8601. Changes under `Unreleased` haven't been tagged yet.

Changes not yet released are fragments in [`changelog.d/`](changelog.d/), one per
pull request; a release gathers them into a section here.

## Unreleased

## v0.3.0 — 2026-12-11

### Added

- **Streaming file transfers in the C ABI.** Every archive exports `_open_read`, `_read`, `_open_write`, `_write`, `_commit`, `_abort` and `_close`, which move a file of any size through the caller's buffer. A download reports its end only when the whole file arrived, an aborted upload says whether the remote file is untouched, and unmounting abandons the transfers still open. In Go they are `MountManager.OpenReader` and `OpenWriter`.

- **Conditional saves of any size.** The unified and WebDAV C archives export `_open_write_if` and `_commit_if`: a streaming upload that replaces the file only if it is still at a revision, reports a conflict as one, and returns the revision it wrote. In Go it is `MountManager.OpenWriterIfMatch` and `Transfer.CommitRevision`.

- **Paged directory listings.** `api.ListDirFunc` and `MountManager.OpenListing` hand a directory over an entry or a batch at a time, `pkg/fsutil` gains `Entries`, `WalkStream`, `WalkSeq` and `GlobSeq`, and every C archive exports `_open_list`, `_list_next` and `_close_list`. S3, Google Drive, OneDrive, Dropbox and SMB hold one page at a time and request no further page once the caller stops. FTP and SFTP still read a directory whole.

- **FTP and SFTP directories are listed as they arrive.** The streaming listing hands each entry of an FTP or SFTP directory over as the server sends it, instead of reading the whole directory first, holding one page whatever the directory's size, and stops reading once the caller stops. An FTP server without MLSD is listed with LIST. Every backend now streams its listings.

- `FileInfo` carries the server's opaque `revision` (for WebDAV, the entity tag), so stat and listdir report it through Go and through the C interfaces' JSON (#70).
- Conditional write, remove and rename: `api.WriteFileIfMatch`, `api.RemoveIfMatch` and `api.RenameIfMatch` in Go, and `networkfs_writefile_if`, `networkfs_remove_if`, `networkfs_rename_if` with their `webdav_` equivalents in C. The server refuses a stale revision while it applies the change, so a client can no longer replace or remove another client's newer edit; a conflict is reported distinctly (`api.ErrPreconditionFailed`, C return code 2) and changes nothing (#70).
- A driver that cannot have the condition enforced refuses every conditional operation (`api.ErrConditionNotSupported`, C return code 3) instead of performing it unconditionally. WebDAV is the only driver that supports them (#70).

- **A WebDAV directory is listed as it arrives.** The streaming listing hands each entry of a WebDAV directory over as the server's answer is read, holding one entry whatever the directory's size, and stops reading once the caller stops. An answer cut short is an error.

- `api.WriteFileIfMatchRevision`, `networkfs_writefile_if_revision` and `webdav_writefile_if_revision` return the revision of the state a conditional write created, so a client carries it into its next conditional write instead of stat'ing for it. A stat after the write could report another client's save that landed in between, and a write at that revision replaced the other client's edit without a conflict. The returned string is freed with `networkfs_free` or `webdav_free`; the existing `*_writefile_if` exports are unchanged (#84).

- `api.SameRevision`, `networkfs_same_revision` and `webdav_same_revision` compare two revisions for whether they name the same state of a file. Apache reports one unchanged WebDAV file as `W/"x"` within a second of a write and as `"x"` after it, so comparing revisions as strings saw a change that never happened; the comparison is RFC 9110's weak comparison for entity tags and exact for anything else, and an empty revision is never the same as anything (#94).

### Changed

- S3 `ListDir` returns objects and directories together in key order, where each page's directories used to follow its files.

- The documentation tells callers to compare revisions with `SameRevision` instead of for string equality (#94).

### Fixed

- **A Dropbox folder is listed whole.** `ListDir` returned only the first page of a folder longer than one.

- Large S3, Dropbox, Google Drive, and WebDAV writes stage their payload in a temporary file once it exceeds 64 KiB. Large uploads need temporary filesystem space for the payload.
- Oversized remote responses and image previews are bounded, and the Google Drive path cache has a fixed size.

- A WebDAV conditional save returns a revision only when the server confirms the target is at the entity tag of the save's own upload (a `HEAD` with `If-None-Match` after the `MOVE`); it never reports a tag the target returned, which could be another client's. When the server does not confirm it, the save still succeeds and the revision is empty, meaning unknown (#84).

- **A per-driver archive reports a failed transfer as a failure.** `<driver>_openfile` for FTP, SFTP, SMB, Dropbox, Google Drive, OneDrive and S3 returned 0 with part of the file when a download was cut short or lost, and `<driver>_writefile` returned 0 for an upload written in part, and, for FTP, SFTP, SMB and Dropbox, for one the server rejected at close. A write longer than 2^31 - 1 bytes wrote only its remainder, and one with a length and no buffer crashed the process; both are now refused. A failed `openfile` leaves `out.data` NULL.

- Mounting a drive again closes the idle connections of the mount it replaces, and lets open transfers finish on that mount. This now covers SMB, SFTP, S3, WebDAV, Google Drive, OneDrive and Dropbox, as it already did FTP.
- Unmounting a WebDAV, Google Drive, OneDrive or Dropbox drive closes its connections.
- A mount that fails leaves the current mount usable, and closes what it opened.
- Replacing an unresponsive SMB mount or closing an unresponsive SFTP mount no longer waits indefinitely for the old server.
- Dropbox closes a download or thumbnail response when its metadata header is invalid.

- A Google Drive or OneDrive upload begun before a remount finishes on the account where it started.
- Remounting a WebDAV, Google Drive, OneDrive or Dropbox drive during another call no longer mixes the two mounts.

- A conditional WebDAV remove or rename sends the revision of the resource it names as `If-Match` as well as in the `If` header, so a server that ignores an entity tag in `If` for a directory, as lighttpd 1.4.85 does, refuses a stale directory remove or rename instead of performing it (#102).
- A WebDAV rename answered `200 OK` succeeds; lighttpd answers 200 to a MOVE of a directory, and the driver accepted only 201 and 204 (#102).
- WebDAV mounts normalize explicit HTTP port 80 and HTTPS port 443 consistently in request URLs, MOVE destinations and tagged conditions, avoiding lighttpd's HTTP 502 response to an equivalent default-port destination while preserving custom ports and IPv6 (#115).

- **WebDAV operations on a directory named without its trailing slash work
  against servers that redirect it.** Apache's mod_dir answers `/dir` with a
  301 to `/dir/`, which Go's HTTP client re-sent as a GET, so Stat, Mkdir,
  Remove and Rename of such a directory failed. A redirect that only adds the
  trailing slash, on the same scheme and host, is now followed with the
  original method, headers and body.

- **A conditional WebDAV move into a missing directory creates nothing.** A
  conditional rename, or the move that commits a conditional save, whose
  destination's parent collection no longer exists fails with `ErrNotFound`
  instead of recreating that collection and trying again, so it no longer
  brings back a directory another client removed. A conditional operation now
  sends only its own request, never a follow-up no precondition covers.

- WebDAV mounts behind HTTP Digest auth now answer `algorithm=MD5-sess` challenges. The session key is computed over the server's nonce as RFC 7616 defines it, so these servers can be mounted (#100).
- Every WebDAV Digest answer names the algorithm it used and sends `nc` as eight hexadecimal digits that count the requests made with the nonce. A server that checks either of these no longer refuses the requests (#100).

- A WebDAV mount whose `url` holds the server path (`https://host/remote.php/dav/files/user`) works against a server that uses HTTP Digest auth: each request's digest is signed for the URI it actually requests, where it used to be signed for the path relative to the mount, and a server that checks the two refused every request (#99).

- A WebDAV mount behind HTTP Digest auth with `algorithm=MD5-sess` works when its `url` holds a path: every answer is signed for the URI the request goes out with (#107).
- A directory named without its trailing slash behind an MD5-sess Digest server survives the server's redirect: the re-sent request is answered under the same session key with the next nonce count (#107).

- A WebDAV Digest answer under `algorithm=SHA-256`, `SHA-512-256` or their `-sess` variants, re-sent for another URI under a session the mount no longer holds, is signed again for that URI with the algorithm it names, not left signed for the URI it was first sent to (#111).

- WebDAV mounts behind HTTP Digest auth answer `algorithm=SHA-256`, `SHA-512-256` and their `-sess` variants, so a server that offers only SHA-256 can be mounted (#108).
- A WebDAV server that offers several Digest challenges is answered with the first one the driver supports, in the server's order of preference, whether the challenges come in separate `WWW-Authenticate` headers or in one (#108).

- A WebDAV mount whose collection path holds an escaped character, such as `/dav%20root`, sends that path escaped once on every request, MOVE Destination and If header, instead of as `/dav%2520root` (#117).

- A WebDAV mount on an IPv6 literal authority, such as `http://[::1]:8080/`, keeps its brackets in every request URL, MOVE Destination and tagged If header instead of failing before its first request.

- **A WebDAV listing cut short is an error.** `ListDir` returned the entries that had arrived, as the whole directory and with no error, when the server's answer ended early, lost its connection or could not be read, an answer that named nothing included. It now fails and returns no entries.

- **WebDAV operations on a directory named without its trailing slash work
  against servers that redirect it and demand HTTP Digest auth.** A digest
  response covers the request URI, and the request re-sent to `/dir/` carried
  the one computed for `/dir`, which Apache refuses with 400. The re-sent
  request now goes out with a digest response signed for the slash-terminated
  URL.

- **A conditional WebDAV save into a missing directory creates nothing.** A
  conditional save (`CreateFileIfMatch`, `WriteFileIfMatch`) whose directory
  no longer exists fails with `ErrNotFound`. Its temporary upload no longer
  recreates a directory another client removed, so a create-only save can no
  longer land inside it.

- **An unconditional WebDAV rename or save answered 409 Conflict no longer
  repeats its MOVE without bound.** The MOVE is sent again only after a missing
  parent collection was created for it, and at most once; otherwise the
  operation fails with `ErrNotFound`. Before, a 409 to a destination at the
  root of the server's URL space, or into a parent the server reported present,
  repeated the MOVE until the goroutine's stack was exhausted (#92).

- A WebDAV conditional save at the revision of a file another client has since removed fails with a precondition conflict on a server that answers its `MOVE` 404 rather than 412, as sabre/dav does. It used to fail as an ordinary error, as if the save's own upload had gone (#91).
- A WebDAV conditional save returns its revision from a server that confirms the target's entity tag by answering the `HEAD` 412 rather than 304, as sabre/dav does. It used to return no revision (#91).

- **A broken WebDAV answer about one resource is an ordinary error.** Where the server's answer was cut short, unreadable or described nothing, `Stat` and `Mkdir` failed only by panicking and recovering, with a stack on stderr, a conditional rename could take the resource to exist, and a conditional save could fail with the same panic. An answer cut off after the resource, which was accepted, is now refused too.

- Remounting FTP disconnects idle sessions from the previous mount immediately and closes active sessions as their operations finish.

### Security

- **go.mod requires go1.26.12 and golang.org/x/net v0.64.0**, which fix an HTTPS proxy's HTTP/2 connection being pooled under the target's authority (GO-2026-7049), and excessive CPU in IDNA processing (GO-2026-7051) and in `httputil.ReverseProxy` forwarding many trailers (GO-2026-7052).

## v0.2.0 — 2026-11-15

### Added

- `MountManager.Acquire` leases a mount for one operation. `Unmount`, and a `Mount` that replaces an ID, wait for leased operations to finish before tearing the old driver down, and refuse new leases at once. Both C archives use it for every operation (#69).

### Changed

- **The module path is `github.com/antimatter-studios/go-networkfs`.** The
  repository moved from `christhomas`; importers change
  `github.com/christhomas/go-networkfs/...` to the new path. No old-path
  alias is kept.

- Mounting an ID that is already mounted unmounts the driver it replaces (#69).

- WebDAV `Mkdir` of a directory that already exists succeeds, and confirms with a PROPFIND that a directory is there (#67).

- `webdav_unmount` of an ID that is not mounted returns 1, and every other export fails for an unknown ID, as the unified archive already did (#66).

- **The family's scripts run in place from rust-fs-core, and this repository
  keeps no copy.** `scripts/core.sh` and `scripts/tier.sh` are gone; CI and
  chores run `../rust-fs-core/scripts/NAME.sh` at the pinned version
  (rust-fs-core 0.3.3, #212).
- **`scripts/resolve-output-budget.sh` is gone with the copies it served.**
  `chore siblings` links the machine's one rust-fs-core checkout beside a
  worktree, and the runner container mounts it at `/rust-fs-core`.

### Fixed

- `networkfs_writefile` and `webdav_writefile` refuse a buffer longer than 2^31 - 1 bytes, or a NULL buffer with a nonzero length, before reading it or sending anything. A 4 GiB length used to wrap to zero and replace the file with an empty one (#65).

- `MountManager` is safe for concurrent use: mounting or unmounting one ID while other mounts are in use no longer races on the mount table (#69).

- WebDAV `Mkdir` over an existing regular file fails and leaves the file alone. A server's 405 answer was read as success whatever was at the path (#67).

- The standalone WebDAV archive keeps one driver per mount ID. Writes and unmounts used to reach whichever server was mounted last, and unmounting one ID disconnected every other (#66).

- A WebDAV save over an existing file replaces it. The upload goes to a unique temporary resource beside the target and is published with a standard MOVE that overwrites, so a server that stores a colliding PUT under another name no longer leaves the old contents at the target (#71).
- A failed WebDAV save, at PUT, part-way through PUT, or at MOVE, keeps the original contents, reports the error and removes its temporary upload (#68).
- The unified and WebDAV C interfaces report a failed upload or a short write instead of returning success before checking the upload result (#71).

- `networkfs_openfile` and `webdav_openfile` return failure when a download ends before its Content-Length, instead of returning success with the bytes received so far (#64).
- A failed openfile now always sets `out.data` to NULL and `out.len` to 0, so the caller has nothing to free whatever the buffer held before (#64).

- **A transient HTTP 5xx from the chore release download no longer fails a CI
  job.** `scripts/ci-install-chore.sh` retries both downloads up to five times
  on any error; the checksum check still guards what was fetched.

### Security

- **go.mod requires go1.26.10**, which distrusts the compromised intermediate
  certificates in `crypto/x509` (GO-2026-6809).

- **go.mod requires go1.26.11**, which fixes the `net/http` server crash from
  a `MaxBytesReader` header race (GO-2026-6859).

## v0.1.5 — 2026-10-02

### Fixed
- **`normPath("//")` is `/`, and `joinPath("//", "0")` is `/0`.** The first
  returned the empty string, which is neither absolute nor idempotent and
  addressed the bucket root when the S3 driver turned it into a key; the
  second doubled the separator. Both were found by the fuzz targets that
  arrived with them (#32).
- **Google Drive and OneDrive normalise `//` to `/` too, and Google Drive
  no longer panics on it** (#41). #32 fixed only S3's copy of `normPath`;
  the other two still returned `""`, and Google Drive's `splitParent` then
  sliced past its end inside the cgo library. All three use one
  `fsutil.NormPath` now.
- **Every driver gives the same name for the root: the empty string.** FTP,
  SFTP and WebDAV returned `/`, while S3, Google Drive and Dropbox returned
  `""`, so a caller could tell which backend answered by asking.
- **The nightly fuzz explorer runs, and keeps what it finds** (#38). It had
  stopped at installing chore on every scheduled run, and its upload path
  could not match a crashing input.

### Added
- Fuzz targets over the code a remote peer's bytes reach: the path helpers,
  the S3 key mapping and Google Drive's token response (#32).

No exported C function changed.

## Before v0.1.4 — merged from upstream

These shipped in the v0.1.x tags; they sat under Unreleased until now.

### Added
- **Three new drivers merged from upstream**: Google Drive (type id 6),
  S3 (type id 7), OneDrive (type id 8). All three refresh OAuth tokens
  transparently where the provider requires it.
- **Combined dispatcher** (`libnetworkfs.a` under `cmd/networkfs`): one
  static archive that blank-imports every driver and exposes a
  `networkfs_*(driver_type, ...)` routing API. Consumers no longer have
  to link eight separate archives to get every backend.
- **Agent-ported test suites** (60 tests total) exercising all five
  pre-existing drivers (FTP, SFTP, SMB, Dropbox, WebDAV) against the
  upstream implementations, catching regressions in the merged tree.
- **Examples updated** to blank-import all eight drivers so
  `examples/list`, `examples/upload`, and `examples/walk` work against
  every registered driver type at runtime.
- **MIT LICENSE file** added to repo root, matching the licence
  declared in `README.md`. No code changes; resolves the missing
  LICENSE flagged by downstream IP review.

## 0.2.0-dev — pre-merge my-work history

The entries below documented work on the `my-work` branch prior to the
upstream merge described above. They have not been released under a
version tag yet; they are preserved here for context.

### Added
- **Dropbox driver** (raw v2 HTTP): `Stat`, `ListDir` (with pagination),
  `Mkdir`, `Remove`, `Rename`, `OpenFile`, `CreateFile`. Config keys
  include `api_endpoint` / `content_endpoint` so tests can swap the
  production URLs for an `httptest.Server` — 15 integration tests run
  against an in-process fake without ever touching real Dropbox.
  Chunked upload sessions (files > 150 MB) are deferred.
- **SMB driver** (hirochachacha/go-smb2, SMB2/3 + NTLMv2): full API
  coverage with streaming `*File` for constant-memory up/download. Unit
  tests cover helpers and guards; integration tests live behind
  `//go:build smb_integration` because no embeddable Go SMB server
  exists — run locally with `SMB_HOST` / `SMB_SHARE` / `SMB_USER` /
  `SMB_PASS` env vars.
- **`pkg/fsutil.Walk`**: recursive traversal helper on top of any
  `api.Driver`. `fsutil.SkipDir` behaves like `filepath.SkipDir`;
  list-failures are delivered to the callback so fn can swallow them
  and keep walking peer subtrees. `examples/walk` rewritten on top of
  it.
- **`hack/genabi`** code generator: single template drives all five
  `cmd/<name>/main.go` cgo wrappers. `make gen` regenerates;
  `make gen-check` fails on drift; CI runs `-check` on every PR.
- **CI matrix**: `test` and `build-archives` jobs now run on both
  `ubuntu-latest` and `macos-latest`.
- **SFTP driver** (pkg/sftp over x/crypto/ssh): password + key auth,
  strict host-key checking via known_hosts, `insecure_host_key` opt-in,
  streaming I/O. Integration tests run against an in-process SSH + SFTP
  subsystem.
- **WebDAV driver** (studio-b12/gowebdav): full API coverage including
  streaming uploads. Integration tests run against an in-process
  `golang.org/x/net/webdav` handler on `httptest`.
- **TUI file browser** in `cmd/tui` using Bubble Tea: driver picker,
  config form per driver schema, file browser with navigation.
- **Makefile** with targets for test, bench, archives, tui,
  coverage-html, vet, tidy, clean.
- **CI pipeline**: `go vet`, `go test -race` + coverage, `gofmt -s`
  check, `golangci-lint`, `govulncheck`, and per-driver c-archive
  builds.
- **Benchmarks** for FTP streaming upload and list under `ftp/bench_test.go`.
- **Examples**: `list`, `upload`, `walk` under `examples/`.
- **Docs**: `docs/ROADMAP.md` (8-tier prioritised plan) and
  `docs/DRIVERS.md` (contributor guide for writing new drivers).

### Changed
- **TUI config schemas** updated: SFTP exposes `insecure_host_key`, SMB
  adds `port` + `domain`, WebDAV adds `insecure`, Dropbox clarifies
  that blank root means the Dropbox root.
- **SMB dial address** uses `net.JoinHostPort` so IPv6 host names are
  bracketed correctly.
- **FTPS TLS**: verify server cert against system roots by default. New
  config keys `ftps_insecure` (opt-in skip) and `ftps_ca_file` (PEM
  pinning) replace the silent `InsecureSkipVerify: true`.
  `MinVersion` pinned to TLS 1.2.
- **FTP upload I/O**: `ftpWriter` now streams through `io.Pipe` instead
  of buffering the entire payload in RAM. Memory stays constant
  regardless of file size.
- **FTP `Stat`** classifies files vs. directories correctly. The old
  List-probe fallback marked every result as a directory on lenient
  servers.
- **pkg/api/cgo/bridge.go** uses pure-Go types across the package
  boundary. The old `*C.char` signatures couldn't cross package
  boundaries in cgo, which meant no c-archive actually built.
- **`DriverError.Error`** uses a value receiver so both `DriverError{}`
  and `&DriverError{}` satisfy `error`.
- **Driver struct naming**: `FTPDriver` → unexported `ftpDriver`.
  Consumers get `ftp.New()` + `ftp.DriverTypeID` only.

### Removed
- `tui` binary that was accidentally committed to the repo root
  (replaced by `build/networkfs` per the Makefile).

### Fixed
- `jlaffaye/ftp` pinned to `v0.2.0` (the prior `v1.0.0` doesn't exist
  upstream and broke `go mod tidy`).
- `ftp.ftpDriver.Mount` returns an actual `error`. Previous code
  returned `api.DriverError{…}` by value against a pointer-receiver
  `Error()`, which didn't satisfy the interface.

## 0.1.0 — initial public drop

Bootstrap commit of the module structure:

- `pkg/api` — Driver interface, FileInfo, error sentinels, MountManager.
- `pkg/api/cgo` — C bridge helpers (initial draft, pre-refactor).
- `ftp/` — FTP driver skeleton migrated from an earlier Go backend.
- `ftp/cmd/ftp/main.go` — first cgo wrapper draft.
- `sftp/`, `smb/`, `dropbox/`, `webdav/` — stubs that register with
  the driver registry and return "not implemented" for every method.
