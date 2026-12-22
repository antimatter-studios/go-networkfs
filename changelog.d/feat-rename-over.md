### Added

- `RenameOver` capability: `api.RenameOver` dispatches to an optional
  `RenameOverer`, returning `ErrNotSupported` for drivers that cannot
  guarantee atomic replacement and never emulating it with remove-then-rename.
- WebDAV replaces an existing target in one `MOVE` with `Overwrite: T`, SMB in
  one rename with `ReplaceIfExists`, and SFTP through
  `posix-rename@openssh.com`.
- The C ABI exports `networkfs_rename_over`, returning `2` for no capability
  and `1` for failure.
