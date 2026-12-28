package urlguard

import (
	"net/url"
	"testing"
)

func TestPolicyResolve(t *testing.T) {
	base, _ := url.Parse("https://graph.microsoft.com/v1.0")
	p := Policy{
		Base:       base,
		Hosts:      []string{"graph.microsoft.com"},
		Subdomains: []string{"sharepoint.com", "1drv.com"},
	}
	cases := []struct {
		name string
		in   string
		want string
		ok   bool
	}{
		{"same origin absolute", "https://graph.microsoft.com/v1.0/page2", "https://graph.microsoft.com/v1.0/page2", true},
		{"same origin relative", "/v1.0/page2", "https://graph.microsoft.com/v1.0/page2", true},
		{"explicit default port", "https://graph.microsoft.com:443/v1.0/page2", "https://graph.microsoft.com:443/v1.0/page2", true},
		{"known subdomain", "https://contoso.sharepoint.com/upload", "https://contoso.sharepoint.com/upload", true},
		{"suffix boundary", "https://evilsharepoint.com/x", "https://evilsharepoint.com/x", false},
		{"lookalike host", "https://graph.microsoft.com.evil.example/x", "https://graph.microsoft.com.evil.example/x", false},
		{"foreign host", "https://evil.example/x", "https://evil.example/x", false},
		{"relative foreign scheme", "//evil.example/x", "//evil.example/x", false},
		{"plain http provider host", "http://graph.microsoft.com/v1.0/page2", "http://graph.microsoft.com/v1.0/page2", false},
		{"non-default port", "https://graph.microsoft.com:8443/x", "https://graph.microsoft.com:8443/x", false},
		{"userinfo", "https://user@graph.microsoft.com/x", "https://user@graph.microsoft.com/x", false},
		{"other scheme", "ftp://graph.microsoft.com/x", "ftp://graph.microsoft.com/x", false},
		{"empty", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := p.Resolve(c.in)
			if c.ok {
				if err != nil {
					t.Fatalf("Resolve(%q): %v", c.in, err)
				}
				if got != c.want {
					t.Errorf("Resolve(%q) = %q, want %q", c.in, got, c.want)
				}
				return
			}
			if err == nil {
				t.Errorf("Resolve(%q) = %q, want error", c.in, got)
			}
		})
	}
}

// A substitute mount over plain HTTP may return same-origin HTTP URLs, while a
// different host still has to be a known provider over HTTPS.
func TestPolicyResolveSubstituteOrigin(t *testing.T) {
	base, _ := url.Parse("http://127.0.0.1:4567/drive/v3")
	p := Policy{
		Base:  base,
		Hosts: []string{"www.googleapis.com"},
	}
	for _, in := range []string{
		"http://127.0.0.1:4567/thumb.png",
		"/thumb.png",
	} {
		if _, err := p.Resolve(in); err != nil {
			t.Errorf("Resolve(%q) on substitute origin: %v", in, err)
		}
	}
	if _, err := p.Resolve("http://127.0.0.1:4568/thumb.png"); err == nil {
		t.Error("different port on substitute host was accepted")
	}
	if _, err := p.Resolve("https://www.googleapis.com/x"); err != nil {
		t.Errorf("provider host over HTTPS rejected: %v", err)
	}
	if _, err := p.Resolve("http://www.googleapis.com/x"); err == nil {
		t.Error("provider host over plain HTTP was accepted")
	}
}
