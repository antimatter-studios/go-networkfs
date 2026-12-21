### Added

- **Dropbox uploads above 150 MiB use upload sessions.** Files above `upload_threshold` (default 150 MiB) are sent with sequential `upload_session/start`, `upload_session/append_v2` and `upload_session/finish` requests in `upload_chunk_size` chunks (default 8 MiB), while smaller files keep the single-shot upload; a failed append or finish reports the error without finishing the session.
