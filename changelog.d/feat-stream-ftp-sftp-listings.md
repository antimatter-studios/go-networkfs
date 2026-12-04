### Added

- **FTP and SFTP directories are listed as they arrive.** The streaming listing hands each entry of an FTP or SFTP directory over as the server sends it, instead of reading the whole directory first, holding one page whatever the directory's size, and stops reading once the caller stops. An FTP server without MLSD is listed with LIST. Every backend now streams its listings.
