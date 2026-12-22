### Added

- `api.WithObserver` attaches an `api.Observer` to a mount. It is told the
  start and end of every driver operation, and of each read, write, close and
  abort of an open file, with the path, error and duration, for metrics or
  traces. Without one nothing changes. The C ABI has no observer.
