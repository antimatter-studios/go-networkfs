### Fixed

- **FTP `Mount` refuses a root that does not exist.** A server that lists a
  missing directory as empty, such as vsftpd, no longer mounts a missing
  `root`; the missing root matches `api.ErrNotFound`.
