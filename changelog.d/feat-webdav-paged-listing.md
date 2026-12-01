### Added

- **A WebDAV directory is listed as it arrives.** The streaming listing hands each entry of a WebDAV directory over as the server's answer is read, holding one entry whatever the directory's size, and stops reading once the caller stops. An answer cut short is an error.
