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
- **`Remove`** deletes a file, or a directory and everything below it
  recursively. **Warning:** removing a directory is irreversible and takes
  its whole subtree, as `rm -rf` does; callers that must not lose contents
  check `Stat` or `ListDir` first. A path that does not exist returns an
  error, never success, and that error matches `ErrNotFound` where the
  driver can recognise it. Some servers report success for deleting
  nothing (S3 answers 204), so the driver has to find out itself. Callers
  that only want the path gone ignore `ErrNotFound`.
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
- **FTP PASV**: passive data connections dial the control connection's
  host with the port from the server's PASV reply; the server-supplied PASV
  host is ignored, so a malicious server cannot redirect data connections to
  another host (SSRF / FTP bounce). `github.com/antimatter-studios/goftp`
  v1.5.0 also offers `Config.TrustPASVHost` for servers whose data
  connections genuinely live on a different host; this driver keeps the safe
  default.
- **SMB encryption**: opt-in with `smb_encrypt=required`; values are `off`
  (the default) and `required`, and any other value is refused. The default
  is not required because existing SMB2 and plaintext servers must keep
  working and the server decides whether the session or share encrypts.
  go-smb2 advertises SMB3 encryption and encrypts when a server enables or
  requires it. With `smb_encrypt=required`, `Mount` fails closed unless
  encrypted traffic is seen on the wire in both directions.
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
  via `<name>_free`. `<name>_free` and `networkfs_free` overwrite a returned
  string's bytes with zero before freeing it; returned byte buffers carry a
  trailing NUL so the same path can scan them safely before freeing them.
- Error codes: `0` success, `1` generic failure, `-1` bad input, and `-2`
  when a per-driver archive that holds one connection is asked to mount a
  second mount ID while another is live. Detailed error text comes back via
  the `outJSON` out-parameter; `<driver>_mount_secrets` reports the refused
  mount ID in its error message.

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

## Authenticating the cloud drivers

The library never opens a browser or signs a user in. The host obtains the
credentials below from the provider and passes them to `Mount` as config
strings, or as JSON through the C ABI. A host with a credential store supplies
them under the same keys as `api.Secret` values through `api.MountWithSecrets`,
or through `networkfs_mount_secrets` on the C ABI; see
[Supplying credentials](../README.md#supplying-credentials). All three drivers
report a missing required key as an `api.DriverError` with code 10, before any
request is sent, and a credential refused while mounting as one with code 12. A
mount that fails leaves the driver's previous mount in place.

For the two OAuth drivers, an error containing `oauth_reauth_required:` means
the provider answered `invalid_grant`: the refresh token is expired or revoked,
and only a new sign-in helps. Look for the text anywhere in the message, since
other context can precede it. Any other refresh failure, such as a wrong
`client_secret` or a network error, does not carry it.

The examples read credentials from the environment into config strings. A host
with a credential store supplies them as `api.Secret` values instead. Do not
write them into source code or pass them on a command line.

### Google Drive authentication

| Key | Required | Meaning |
|---|---|---|
| `client_id` | yes | OAuth client ID |
| `client_secret` | yes | OAuth client secret. Google issues one for desktop clients too |
| `refresh_token` | yes | Refresh token issued to that client |
| `access_token` | no | A current access token, which saves a refresh while mounting |
| `api_base_url` | no | Replaces Google's hosts, for tests against a fake server |

Service-account JSON keys are not supported: the driver only uses the
refresh-token grant. To obtain a refresh token:

1. Create a Google Cloud project, enable the Google Drive API and configure the
   OAuth consent screen.
2. Create an OAuth client of type **Desktop app**.
3. Run Google's [authorization-code flow for installed apps][g-native], with
   PKCE and a loopback redirect, and request one of these [scopes][g-scopes]:

   | Scope | What the mount can do |
   |---|---|
   | `https://www.googleapis.com/auth/drive` | Read and write the whole drive |
   | `https://www.googleapis.com/auth/drive.readonly` | Read the whole drive; writes are refused |
   | `https://www.googleapis.com/auth/drive.file` | Read and write only files created by, or opened with, this OAuth client |

4. Keep the `refresh_token` from the token response. Do not ask Google to bind
   it with DPoP, because the driver sends no DPoP proof.

```go
driver, _ := api.GetDriver(gdrive.DriverTypeID)
err := driver.Mount(ctx, map[string]string{
	"client_id":     os.Getenv("GDRIVE_CLIENT_ID"),
	"client_secret": os.Getenv("GDRIVE_CLIENT_SECRET"),
	"refresh_token": os.Getenv("GDRIVE_REFRESH_TOKEN"),
})
```

**When the access token expires**, Google answers 401. The driver refreshes the
token and repeats the request once, so the caller sees nothing. It does not
refresh ahead of expiry.

**When the refresh token is invalid**, `Mount` fails with `gdrive: initial token
refresh failed: oauth_reauth_required: ...`. On a live mount, the first call
after the access token expires fails with `401 and refresh failed:
oauth_reauth_required: ...`, and so does every later one until the host mounts
again with a new token. If `access_token` is supplied and still valid, `Mount`
does not try the refresh token, so a bad one only shows up later.

Google [expires refresh tokens][g-expiry] that the user revokes or that go
unused for six months. While the consent screen of an external app has the
status **Testing**, they last seven days. The driver keeps using the refresh
token it was given and does not read a replacement from Google's response.

A missing scope is not an expired token: it is reported as `API HTTP 403: ...`
(`upload HTTP 403: ...` for an upload) and is not retried.

[g-native]: https://developers.google.com/identity/protocols/oauth2/native-app
[g-scopes]: https://developers.google.com/workspace/drive/api/guides/api-specific-auth
[g-expiry]: https://developers.google.com/identity/protocols/oauth2#expiration

### S3 authentication

| Key | Required | Meaning |
|---|---|---|
| `endpoint` | yes | `host` or `host:port`, without a scheme or path |
| `bucket` | yes | Bucket name. The bucket must exist |
| `access_key_id` | yes | Access key ID |
| `secret_access_key` | yes | Secret access key |
| `session_token` | no | Session token. Required with temporary (STS) credentials |
| `region` | no | Region used to sign requests. Default `us-east-1` |
| `secure` | no | `false` uses plain HTTP. Anything else, or nothing, uses HTTPS |
| `use_path_style` | no | `true` puts the bucket in the path (`host/bucket/key`) for every request |
| `prefix` | no | Key prefix to use as the root of the mount. Surrounding slashes are ignored |

The credentials come only from these keys. The driver does not read `AWS_*`
variables, `~/.aws` profiles or instance roles, and does not call STS. For AWS,
create an [access key][s3-keys] for an IAM user, or obtain
[temporary credentials][s3-temp] and pass all three parts. Other services issue
key pairs in their own consoles.

The identity needs these IAM actions:

| Action | Resource | Used for |
|---|---|---|
| `s3:ListBucket` | the bucket | mounting, listing, `Stat` on a directory |
| `s3:GetObject` | its objects | reading, `Stat`, and the source of a rename |
| `s3:PutObject` | its objects | writing, `Mkdir`, and the target of a rename |
| `s3:DeleteObject` | its objects | removing, and the source of a rename |
| `s3:AbortMultipartUpload` | its objects | cleaning up a failed large upload |

Mounting [checks the bucket][s3-head] without sending `prefix`. A policy that
allows `s3:ListBucket` only under an `s3:prefix` condition therefore fails the
mount, even when `prefix` matches it.

**Endpoint and region.** For AWS use `s3.amazonaws.com` and set `region` to the
bucket's region. The driver does not discover the region, so a wrong one fails
the mount. For another service use its own host and the region it documents.

**Addressing.** Without `use_path_style`, the bucket goes in the host name for
Amazon, Google and Aliyun endpoints and in the path for any other host. A bucket
name containing a dot also goes in the path under HTTPS.

**Plain HTTP.** Set `secure` to `false` only for a server on a network you
trust: file contents and any session token are sent unencrypted.

```go
driver, _ := api.GetDriver(s3.DriverTypeID)
err := driver.Mount(ctx, map[string]string{
	"endpoint":          "s3.amazonaws.com",
	"region":            "eu-west-1",
	"bucket":            "example-bucket",
	"access_key_id":     os.Getenv("AWS_ACCESS_KEY_ID"),
	"secret_access_key": os.Getenv("AWS_SECRET_ACCESS_KEY"),
	"session_token":     os.Getenv("AWS_SESSION_TOKEN"), // empty for a long-lived key
})
```

A self-hosted server typically needs `"endpoint": "s3.example.internal:9000"`
and `"use_path_style": "true"`.

**When a credential is rejected while mounting**, the check is a `HEAD` request,
whose response has no body to give a reason. A 403 becomes `s3 bucket check:
Access Denied.`, whether the key is wrong or lacks permission. An expired token
can appear as `s3 bucket check: 400 Bad Request`. A missing bucket is reported
as `s3: bucket not found: <name>`.

**When a credential expires or is revoked on a live mount**, calls fail with the
service's error, and the driver never renews credentials. `ListDir` and `Stat`
carry the service's code, such as `ExpiredToken` or `InvalidAccessKeyId`, which
`minio.ToErrorResponse(err).Code` returns. `OpenFile` also starts with a `HEAD`
and reports only `Access Denied.` or `400 Bad Request`. The client retries
`ExpiredToken` up to ten times, so that failure can take several seconds. To
continue, mount again with new credentials, before the old ones expire if
possible.

[s3-keys]: https://docs.aws.amazon.com/IAM/latest/UserGuide/id_credentials_access-keys.html
[s3-temp]: https://docs.aws.amazon.com/IAM/latest/UserGuide/id_credentials_temp_use-resources.html
[s3-head]: https://docs.aws.amazon.com/AmazonS3/latest/API/API_HeadBucket.html

### OneDrive authentication

| Key | Required | Meaning |
|---|---|---|
| `client_id` | yes | Application (client) ID of the Microsoft Entra app registration |
| `refresh_token` | yes | Refresh token issued to that app, with `offline_access` |
| `client_secret` | no | Only for a confidential (web) app. Leave it out for a public client |
| `api_base_url` | no | Replaces Microsoft's hosts, for tests against a fake server |

The driver opens the signed-in user's own drive (`/me/drive`). It implements
neither sign-in flow below, only the refresh that follows.

1. Register an app in the Microsoft Entra admin center. The driver always
   refreshes at the `/common` endpoint, which [refuses single-tenant
   apps][ms-errors] (`AADSTS50194`), so choose a multitenant account type, and
   one that includes personal Microsoft accounts if you need those.
2. Request these delegated scopes: `offline_access`, without which no refresh
   token is issued, and `Files.ReadWrite`. `Files.Read` is enough for a mount
   that only reads.
3. Sign the user in with one of these flows:
   - **[Device code][ms-device]**, for hosts without a browser. Set **Allow
     public client flows** to **Yes** in the registration. The host requests a
     code from `/common/oauth2/v2.0/devicecode`, shows the user the code and the
     address, and polls `/common/oauth2/v2.0/token` until they finish. This flow
     has no redirect, and PKCE does not apply to it.
   - **[Authorization code with PKCE][ms-code]**, for hosts that can open a
     browser. Register an `http://localhost` redirect for a mobile and desktop
     application. Do not use a single-page application redirect: its refresh
     tokens last 24 hours and cannot be redeemed outside a browser.
4. Keep the `refresh_token` from the token response.

Both flows normally use a public client, which has no secret. Microsoft rejects
a refresh that sends one for a public client (`AADSTS700025`). A web app
registration does need its secret, and then `client_secret` is sent with every
refresh.

```go
driver, _ := api.GetDriver(onedrive.DriverTypeID)
err := driver.Mount(ctx, map[string]string{
	"client_id":     os.Getenv("ONEDRIVE_CLIENT_ID"),
	"refresh_token": os.Getenv("ONEDRIVE_REFRESH_TOKEN"),
})
```

**When the access token expires**, the caller sees nothing. The driver refreshes
it when less than 60 seconds remain, and once more if Microsoft Graph still
answers 401.

**When the refresh token is invalid**, `Mount` fails with `onedrive: initial
token refresh failed: oauth_reauth_required: ...`. On a live mount, calls fail
with `oauth_reauth_required: ...` from the next refresh on, until the host
mounts again with a new token.

**Rotation.** Microsoft returns a new refresh token with each refresh. The
driver uses the newest one for the rest of the mount and exposes it through
`api.RefreshTokenProvider.RefreshToken` in Go, and through
`networkfs_get_refresh_token` / `onedrive_get_refresh_token` on the C ABI while
the mount is live. Store the returned token and mount again with it. That works
because Microsoft [does not revoke a refresh token when it is used][ms-refresh],
but the stored token still reaches the end of its own lifetime: 90 days for most
accounts, and less for some. Plan for a new sign-in by then.

A missing scope is not an expired token: Graph answers 403, which the driver
returns as `api.ErrPermissionDenied`.

[ms-errors]: https://learn.microsoft.com/en-us/entra/identity-platform/reference-error-codes
[ms-device]: https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-device-code
[ms-code]: https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-auth-code-flow
[ms-refresh]: https://learn.microsoft.com/en-us/entra/identity-platform/refresh-tokens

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
