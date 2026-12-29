### Fixed

- **Per-driver C ABI archives route by mount ID and refuse a second live ID.** One connection per archive is mounted under one ID at a time; mounting another ID returns `-2` (and `mount_secrets` returns `-1` with a message naming both IDs), calls naming any other ID fail with `mount not found` instead of using another mount's driver, and unmounting an unmounted ID leaves the live mount alone (#316).
