### Fixed

- The per-driver archives give each call a deadline, as `libnetworkfs.a` does:
  `deadline_ms` in the mount config, the new `<driver>_set_deadline_ms`, or
  `NETWORKFS_CALL_TIMEOUT_MS`. A call that passes it returns `4`; before, the
  archives ignored all three and waited as long as the server did.
