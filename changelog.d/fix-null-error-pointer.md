### Fixed

- **A `NULL` string out-pointer no longer crashes the process.** The exports of `libnetworkfs.a` and of the per-driver archives that wrote an error message or JSON through a `NULL` `char**` now skip the string and return their documented code.
- **A failed `listdir`, and a failed `<driver>_stat`, no longer leaks its error message.** Each failed call through `libnetworkfs.a` or a per-driver archive kept a second copy of the message that the caller could not free.
- **`networkfs_get_thumbnail` returns `1` for a `NULL` `out` instead of crashing the process.** A failed call now leaves `out.data` `NULL` and `out.len` `0`.
