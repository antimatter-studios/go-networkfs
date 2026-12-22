### Added

- `Checksum` capability: `api.Checksum` dispatches to an optional
  `Checksumer`, returning `ErrNotSupported` for drivers without it and
  `ErrUnsupportedAlgorithm` for an algorithm a driver cannot compute.
- S3 returns the object's ETag from HEAD, FTP uses the server's `HASH` or
  `XCRC`/`XSHA`/`XMD5` command, and Dropbox returns the native
  `content_hash` from metadata; none downloads the file.
- The C ABI exports `networkfs_checksum` and the per-driver checksum
  symbols, returning `2` for no capability and `3` for an unsupported
  algorithm.
