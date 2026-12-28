package webdav

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

// A host-and-port config must not silently choose cleartext HTTP just because
// the port is 80 or 8080. HTTPS is the default; cleartext requires an explicit
// scheme or an explicit http URL.
func TestHostPortConfigDefaultsToHTTPSAndOptsIntoCleartextExplicitly(t *testing.T) {
	cases := []struct {
		name   string
		config map[string]string
		want   string
	}{
		{"port 80 defaults to https", map[string]string{"host": "dav.example", "port": "80"}, "https://dav.example:80"},
		{"port 8080 defaults to https", map[string]string{"host": "dav.example", "port": "8080"}, "https://dav.example:8080"},
		{"port 443 defaults to https", map[string]string{"host": "dav.example", "port": "443"}, "https://dav.example"},
		{"explicit http scheme on port 80", map[string]string{"host": "dav.example", "port": "80", "scheme": "http"}, "http://dav.example"},
		{"explicit http scheme on port 8080", map[string]string{"host": "dav.example", "port": "8080", "scheme": "http"}, "http://dav.example:8080"},
		{"explicit https scheme", map[string]string{"host": "dav.example", "port": "8080", "scheme": "https"}, "https://dav.example:8080"},
		{"explicit http url stays http", map[string]string{"url": "http://dav.example:8080"}, "http://dav.example:8080"},
		{"explicit https url stays https", map[string]string{"url": "https://dav.example:8443"}, "https://dav.example:8443"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			originalTransport := http.DefaultTransport
			http.DefaultTransport = defaultPortRoundTripper(func(request *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    request,
				}, nil
			})
			t.Cleanup(func() { http.DefaultTransport = originalTransport })

			driver := &WebDAVDriver{}
			if err := driver.Mount(context.Background(), tc.config); err != nil {
				t.Fatalf("mount %v: %v", tc.config, err)
			}
			t.Cleanup(func() { _ = driver.Unmount(context.Background()) })
			m, release := driver.mounts.Acquire()
			if m == nil {
				t.Fatal("mount is not available")
			}
			got := m.baseURL
			release()
			if got != tc.want {
				t.Errorf("base URL = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMountRejectsUnknownExplicitScheme(t *testing.T) {
	originalTransport := http.DefaultTransport
	http.DefaultTransport = defaultPortRoundTripper(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    request,
		}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = originalTransport })

	driver := &WebDAVDriver{}
	err := driver.Mount(context.Background(), map[string]string{
		"host": "dav.example", "port": "80", "scheme": "ftp",
	})
	if err == nil {
		t.Fatal("unknown scheme was accepted")
	}
	if !strings.Contains(err.Error(), "scheme") {
		t.Errorf("error %q does not name the scheme", err)
	}
}
