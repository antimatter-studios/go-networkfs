### Fixed
- S3 and Google Drive errors match `api.ErrPermissionDenied` for a refused credential or permission and `api.ErrNotFound` for a missing file, with the provider's own error reachable through `errors.As`: a `minio.ErrorResponse`, or the new `gdrive.APIError` with Drive's status and reason. `minio.ToErrorResponse` does not look inside a wrapped error, so callers that used it need `errors.As`.
- A Google Drive 403 for a rate limit, a quota or an unsupported request, a missing S3 bucket and an archived S3 object match neither.
- S3 `Remove` no longer reports success, and `Stat` and `Rename` no longer report a missing file, when the server refused to say whether the file exists.
