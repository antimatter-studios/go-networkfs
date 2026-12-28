### Fixed

- A download whose call deadline ends is closed by `openfile` even when cancellation has other work to do first, so the server connection is not left open.
