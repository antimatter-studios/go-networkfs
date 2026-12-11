### Security

- **go.mod requires go1.26.12 and golang.org/x/net v0.64.0**, which fix an HTTPS proxy's HTTP/2 connection being pooled under the target's authority (GO-2026-7049), and excessive CPU in IDNA processing (GO-2026-7051) and in `httputil.ReverseProxy` forwarding many trailers (GO-2026-7052).
