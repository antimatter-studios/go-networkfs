// Package urlguard validates URL values supplied by a remote API response
// before the driver follows them, attaches credentials to them or fetches them.
//
// A response-supplied absolute URL is accepted only when it uses HTTPS and
// names a host the provider controls, or when it has the same origin as the
// mount's configured base URL. The latter keeps a mount pointed at a local
// substitute (api_base_url) working, and lets relative links resolve against
// that mount. Userinfo and non-default ports on provider hosts are refused so
// the URL cannot be read as one host while connecting to another.
package urlguard

import (
	"fmt"
	"net/url"
	"strings"
)

// Policy is the set of origins a mount will follow response-supplied URLs to.
type Policy struct {
	// Base is the mount's configured endpoint. URLs with the same origin
	// (scheme, host and port) as Base are allowed, including relative URLs.
	Base *url.URL
	// Hosts are exact provider hostnames allowed over HTTPS on the default
	// port. Matching ignores ASCII case and a trailing root dot.
	Hosts []string
	// Subdomains are provider DNS suffixes. A host matches when it equals
	// the suffix or has the suffix after a dot boundary.
	Subdomains []string
}

// Resolve validates raw against the policy and returns the resolved URL
// string to request. Relative references resolve against p.Base.
func (p Policy) Resolve(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("empty URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	if p.Base == nil {
		return "", fmt.Errorf("invalid URL %q: no base origin configured", raw)
	}
	if u.Host == "" {
		u = p.Base.ResolveReference(u)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", fmt.Errorf("invalid URL %q: unsupported scheme %q", raw, u.Scheme)
	}
	if u.User != nil {
		return "", fmt.Errorf("invalid URL %q: userinfo is not allowed", raw)
	}
	host := normalizeHost(u.Hostname())
	if host == "" {
		return "", fmt.Errorf("invalid URL %q: missing host", raw)
	}

	if sameOrigin(u, p.Base) {
		return u.String(), nil
	}
	if u.Scheme != "https" {
		return "", fmt.Errorf("invalid URL %q: scheme %q is not allowed", raw, u.Scheme)
	}
	if port := u.Port(); port != "" && port != "443" {
		return "", fmt.Errorf("invalid URL %q: port %q is not allowed", raw, port)
	}
	if !p.allowsHost(host) {
		return "", fmt.Errorf("invalid URL %q: host %q is not an allowed provider host", raw, host)
	}
	return u.String(), nil
}

func (p Policy) allowsHost(host string) bool {
	for _, h := range p.Hosts {
		if host == normalizeHost(h) {
			return true
		}
	}
	for _, suffix := range p.Subdomains {
		s := normalizeHost(suffix)
		if s == "" {
			continue
		}
		if host == s || strings.HasSuffix(host, "."+s) {
			return true
		}
	}
	return false
}

func normalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

func sameOrigin(u, base *url.URL) bool {
	if !strings.EqualFold(u.Scheme, base.Scheme) {
		return false
	}
	if normalizeHost(u.Hostname()) != normalizeHost(base.Hostname()) {
		return false
	}
	return effectivePort(u) == effectivePort(base)
}

func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}
