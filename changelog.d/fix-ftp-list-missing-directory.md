### Fixed

- **Listing a missing FTP directory is an error on servers that list it as empty.** vsftpd does, so `ListDir` and `ListDirFunc` returned no entries and no error; the error now matches `api.ErrNotFound`. The driver asks the server again only after an empty listing. Where the server's answers do not settle whether the directory exists, the listing stays empty with no error.
