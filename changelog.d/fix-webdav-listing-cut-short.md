### Fixed

- **A WebDAV listing cut short is an error.** `ListDir` returned the entries that had arrived, as the whole directory and with no error, when the server's answer ended early, lost its connection or could not be read, an answer that named nothing included. It now fails and returns no entries.
