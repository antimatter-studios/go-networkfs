### Added
- Optional `api.RangeReader` capability and `api.ReadAt(off, len)` for random-access reads over native FTP `REST`, SFTP/SMB offsets and WebDAV/S3/Dropbox/cloud `Range:` requests, returning `io.EOF` only when no bytes remain.
- `networkfs_read_at` (and per-driver `_read_at`) exposes handle-based random-access reads on the C ABI while existing sequential transfer calls keep working.

### Fixed
- A cancelled WebDAV call's cleanup no longer closes the connection a later call has already started on the same mount.
- An FTP range read keeps its requested bytes without treating the server's aborted-transfer reply as a failure after a full range closes the data connection.
