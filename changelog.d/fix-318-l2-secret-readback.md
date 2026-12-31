### Added
- `api.MemorySecret.RevealInto` and `api.RevealInto` copy a credential into a caller-owned byte slice that the caller can wipe; `Reveal` still returns an immutable Go string.

### Fixed
- Every C ABI `*_free` and `networkfs_free` overwrites a returned string's bytes with zero before freeing it, including the refresh token readback.
