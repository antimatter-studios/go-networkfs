### Fixed
- WebDAV `Remove` and `RemoveIfMatch` of a path when the connection fails now carry the connection's own error instead of a synthetic status 400 that no server sent.
