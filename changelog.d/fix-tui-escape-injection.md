### Security

- **TUI file names cannot inject terminal escape sequences.** Remote entry names, paths, status messages and preview titles render control bytes (ESC, CSI/OSC, CR/LF, C0/C1, DEL and invalid UTF-8) as visible escapes, while the raw paths used for driver operations stay unchanged and ordinary names render as before.
