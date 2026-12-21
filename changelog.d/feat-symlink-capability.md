### Added

- **Symlinks: SFTP reads and creates symbolic links.** `api.Readlinker` and `api.Symlinker` are optional capabilities, `api.Readlink` and `api.Symlink` return `api.ErrNotSupported` untouched for drivers without them, SFTP implements both, and the C ABI exports `networkfs_readlink`/`networkfs_symlink` (and `sftp_readlink`/`sftp_symlink`) with return code `2` for a driver without the capability.
