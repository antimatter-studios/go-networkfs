### Fixed
- S3 `Remove` of a path that does not exist returns `api.ErrNotFound`, and `s3_remove` and `networkfs_remove` a non-zero status, where they used to report success.
