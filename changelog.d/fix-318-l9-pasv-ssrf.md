### Security

- **FTP passive data connections ignore the server-supplied PASV host (#318 L9).** The client uses the control connection's remote host with the PASV-advertised port, so a malicious or compromised FTP server cannot make it open TCP connections to an arbitrary host and port (SSRF / FTP bounce). This consumes `github.com/antimatter-studios/goftp` v1.5.0, where `Config.TrustPASVHost` restores the old behaviour for servers whose data connections genuinely live on another host.
