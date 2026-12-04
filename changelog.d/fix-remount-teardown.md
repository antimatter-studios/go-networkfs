### Fixed
- Mounting a drive again closes the idle connections of the mount it replaces, and lets open transfers finish on that mount. This now covers SMB, SFTP, S3, WebDAV, Google Drive, OneDrive and Dropbox, as it already did FTP.
- Unmounting a WebDAV, Google Drive, OneDrive or Dropbox drive closes its connections.
- A mount that fails leaves the current mount usable, and closes what it opened.
- Replacing an unresponsive SMB mount or closing an unresponsive SFTP mount no longer waits indefinitely for the old server.
- Dropbox closes a download or thumbnail response when its metadata header is invalid.
