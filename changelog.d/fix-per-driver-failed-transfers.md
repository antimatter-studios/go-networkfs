### Fixed

- **A per-driver archive reports a failed transfer as a failure.** `<driver>_openfile` for FTP, SFTP, SMB, Dropbox, Google Drive, OneDrive and S3 returned 0 with part of the file when a download was cut short or lost, and `<driver>_writefile` returned 0 for an upload written in part, and, for FTP, SFTP, SMB and Dropbox, for one the server rejected at close. A write longer than 2^31 - 1 bytes wrote only its remainder, and one with a length and no buffer crashed the process; both are now refused. A failed `openfile` leaves `out.data` NULL.
