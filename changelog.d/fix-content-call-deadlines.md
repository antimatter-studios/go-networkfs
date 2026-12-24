### Added

- `api.ReadFileContext`, `api.WriteFileIfMatchContext`,
  `api.RemoveIfMatchContext` and `api.RenameIfMatchContext` wait no longer than
  their context.

### Changed

- `_writefile` and `networkfs_get_thumbnail` return `4` when their deadline
  passes, as the other calls do; they returned `1` and `3`.

### Fixed

- A call deadline covers the contents of a file: `_openfile` and `_writefile`
  no longer wait past it for a server that stops part way through. The same
  goes for `api.WriteFileContext`.
- `_writefile_if`, `_writefile_if_revision`, `_remove_if` and `_rename_if` have
  the deadline of other calls, and return `4` when it passes.
