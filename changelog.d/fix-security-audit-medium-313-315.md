### Security

- **OneDrive serializes token refreshes.** Concurrent refreshes no longer race on a rotated refresh token, so the last issued token is the one retained and returned to the host (#313).
- **WebDAV host-and-port mounts default to HTTPS.** Ports 80 and 8080 no longer silently select cleartext HTTP; an explicit `scheme=http` or `http://` URL opts in (#314).
- **The C ABI whole-file read is bounded.** `openfile` and `api.ReadFileContext` reject files larger than 64 MiB with a bounded error instead of an unbounded `io.ReadAll` (#315).
