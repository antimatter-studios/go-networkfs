### Fixed
- `Remove` deletes a directory and everything below it recursively on every driver, so S3, FTP and SFTP no longer refuse a non-empty directory while WebDAV, SMB, Dropbox, Google Drive and OneDrive remove it.
