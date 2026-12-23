### Fixed
- WebDAV and SMB `Remove` of a path that does not exist returns `api.ErrNotFound`, and `webdav_remove`, `smb_remove` and `networkfs_remove` a non-zero status, where they used to report success.
- WebDAV `Remove` sends its DELETE once. A refused DELETE used to be repeated, and was reported as success when the repeat was answered 404.
- SMB `Remove` returns the connection's error when the connection is lost during the delete and the path is gone afterwards. It used to report success.
