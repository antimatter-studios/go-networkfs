Samba server for the SMB driver's integration tests.

The SMB driver cannot be tested without a real server, and there is no
in-process Go SMB server to stand in for one. This image is that server:
user "smbuser", a writable share "tmp" and a read-only share "tmp2", both
backed by the same directory.

The shared Alpine image carries Samba 4.22 (Alpine 3.23) so the writable
share can store and expose SMB2 reparse-point symlinks for
`TestIntegrationSymlinksCannotEscapeMountRoot`. Samba 4.21+ requires privilege
to set reparse points, so `smbuser` is listed in `admin users` for `tmp`.
