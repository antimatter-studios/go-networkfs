### Fixed

- **A `NULL` string out-pointer no longer crashes the process.** The exports of `libnetworkfs.a` and of the per-driver archives that wrote an error message or JSON through a `NULL` `char**` now skip the string and return their documented code.
