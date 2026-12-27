### Fixed

- A per-driver archive's `_mount_secrets` export honors `deadline_ms` in its mount config, and `webdav_mount_secrets` ends at its call deadline instead of waiting on the server forever.
- A per-driver archive's `_get_thumbnail` export returns `4` when its call deadline passes, matching `networkfs_get_thumbnail`.
