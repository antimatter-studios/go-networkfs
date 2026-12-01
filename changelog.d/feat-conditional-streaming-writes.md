### Added

- **Conditional saves of any size.** The unified and WebDAV C archives export `_open_write_if` and `_commit_if`: a streaming upload that replaces the file only if it is still at a revision, reports a conflict as one, and returns the revision it wrote. In Go it is `MountManager.OpenWriterIfMatch` and `Transfer.CommitRevision`.
