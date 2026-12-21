### Added
- `api.Driver` and `api.MountManager` operations take a `context.Context`, and cancelling it aborts a blocked call with an error wrapping `context.Canceled` or `context.DeadlineExceeded`.
- The unified C ABI creates a context per call with a configurable deadline (`deadline_ms`, `networkfs_set_deadline_ms`, or `NETWORKFS_CALL_TIMEOUT_MS`) and returns code `4` when it expires.
