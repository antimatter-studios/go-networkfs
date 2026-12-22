### Added

- `api.WithLogger` attaches a `log/slog` logger to one mount through the
  context given to `Mount`. Drivers log reconnects, retries, token refreshes
  and slow operations through it, with the mount, driver and operation, and
  never a credential, path or server's answer. Without one nothing is logged.
- `api.WithSlowThreshold` sets how long an operation may take before it is
  logged as slow; the default is five seconds.
