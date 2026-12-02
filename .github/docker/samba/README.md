Samba server for the SMB driver's integration tests.

The SMB driver cannot be tested without a real server, and there is no
in-process Go SMB server to stand in for one. This image is that server:
user "smbuser", a writable share "tmp" and a read-only share "tmp2", both
backed by the same directory.
