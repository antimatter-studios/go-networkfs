### Added

- **Streaming file transfers in the C ABI.** Every archive exports `_open_read`, `_read`, `_open_write`, `_write`, `_commit`, `_abort` and `_close`, which move a file of any size through the caller's buffer. A download reports its end only when the whole file arrived, an aborted upload says whether the remote file is untouched, and unmounting abandons the transfers still open. In Go they are `MountManager.OpenReader` and `OpenWriter`.
