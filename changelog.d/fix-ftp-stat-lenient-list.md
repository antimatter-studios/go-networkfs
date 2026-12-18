### Fixed

- **FTP Stat lists the parent directory on lenient servers.** A server that refuses MLST and answers `LIST -d <file>` with a matching directory entry no longer makes `Stat` report a regular file as a directory, and the file's real size is returned.
