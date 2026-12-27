### Fixed

- **Google Drive checks cached IDs against the file's current location.** A cached file that another client trashed, moved or renamed is resolved again before reads, uploads, renames and removals use it, and renaming or removing a folder drops every cached path below it.
