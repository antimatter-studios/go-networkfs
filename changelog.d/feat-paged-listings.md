### Added

- **Paged directory listings.** `api.ListDirFunc` and `MountManager.OpenListing` hand a directory over an entry or a batch at a time, `pkg/fsutil` gains `Entries`, `WalkStream`, `WalkSeq` and `GlobSeq`, and every C archive exports `_open_list`, `_list_next` and `_close_list`. S3, Google Drive, OneDrive, Dropbox and SMB hold one page at a time and request no further page once the caller stops. FTP, SFTP and WebDAV still read a directory whole.

### Changed

- S3 `ListDir` returns objects and directories together in key order, where each page's directories used to follow its files.

### Fixed

- **A Dropbox folder is listed whole.** `ListDir` returned only the first page of a folder longer than one.
