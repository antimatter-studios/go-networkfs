### Changed

- **Driver methods no longer take a mount ID.** `api.Driver`, the eight drivers, their optional capabilities, the Go helpers and the cgo dispatcher use the driver selected by `MountManager`, which owns the ID-to-driver table; the C ABI entrypoints keep their public `mount_id` signatures.
