### Security

- **SFTP verifies SSH host keys by default.** A mount uses the configured
  `known_hosts` file (or `~/.ssh/known_hosts`) and fails closed when the host
  key is unknown or the file is unusable; `insecure_host_key=true` is the
  explicit opt-out.
- **FTPS verifies TLS certificates by default.** Certificates are checked
  against system roots or the PEM bundle named by `ftps_ca_file`;
  `ftps_insecure=true` is the explicit opt-out, and TLS 1.2 is the minimum.
- **Mount paths stay inside their configured root.** FTP, SFTP, WebDAV and SMB
  refuse paths whose cleaned form or symlink target escapes the mount root,
  and recursive removal deletes only entries beneath that root.
