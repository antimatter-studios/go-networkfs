### Fixed
- Dropbox, FTP, SFTP and SMB errors for a path that does not exist match `api.ErrNotFound`, with the library's own error still reachable through `errors.As` or `errors.Is`.
- FTP has no reply of its own for a missing path, so after a refusal the driver lists the parent directory. The error matches only when that listing, or the server's wording, shows the path is missing.
