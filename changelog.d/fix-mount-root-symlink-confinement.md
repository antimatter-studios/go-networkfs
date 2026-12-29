### Fixed

- **FTP and SMB mount roots refuse symlink escapes.** FTP resolves symlinks
  from MLSD/LIST metadata and SMB from Lstat/Readlink, rejecting links whose
  target leaves the configured root and refusing links whose target cannot be
  proven contained. Recursive removal deletes symlinks without following them.
