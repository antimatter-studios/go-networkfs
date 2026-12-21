### Added

- **Free-space queries: SFTP reports filesystem usage.** `api.StatFSer` is an optional capability returning `api.FSInfo` (total, free, used and available bytes), `api.StatFS` returns `api.ErrNotSupported` untouched for drivers without it, SFTP implements it over `statvfs@openssh.com`, and the C ABI exports `networkfs_statfs`/`sftp_statfs` with return code `2` when the capability is absent.
