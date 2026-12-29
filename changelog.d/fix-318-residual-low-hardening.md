### Security

- **Residual low-severity hardening (#318).** A context-ended `ReadFileContext` waits for the download to close before returning; SFTP closes the wrapped connection on a failed SSH handshake; Google Drive escapes file IDs in URL paths and parent IDs in lookup queries; huge call deadlines no longer overflow into an already-expired context; and the TUI masks secrets with a fixed width that does not reveal their length.
