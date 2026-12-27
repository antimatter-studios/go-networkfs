### Fixed
- SFTP `ListDir` and `ListDirFunc` of a regular file return an error saying the path is not a directory instead of `os.ErrNotExist` ("file does not exist"), which OpenSSH's `SSH_FX_NO_SUCH_FILE` answer used to produce.
