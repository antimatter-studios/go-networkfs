### Fixed

- Large S3, Dropbox, Google Drive, and WebDAV writes stage their payload in a temporary file once it exceeds 64 KiB. Large uploads need temporary filesystem space for the payload.
- Oversized remote responses and image previews are bounded, and the Google Drive path cache has a fixed size.
