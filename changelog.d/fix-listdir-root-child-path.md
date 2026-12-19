### Fixed

- **FTP and SFTP listings return one separator per child path.** `ListDir` at the mount root or with a trailing slash no longer returns `//name` or `/sub//name`.
