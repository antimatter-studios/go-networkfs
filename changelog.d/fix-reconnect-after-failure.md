### Fixed

- **A failed reconnect no longer ends an FTP, SFTP or SMB mount.** When a connection dropped and the first attempt to make it again failed, every later operation answered `not connected` until the host remounted. The next operation now tries to connect again, and reports the connection's own error while the server is still away.
