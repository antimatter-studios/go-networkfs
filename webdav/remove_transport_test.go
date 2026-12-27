package webdav

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	dav "golang.org/x/net/webdav"
)

// Remove and RemoveIfMatch carry the connection's own failure when the server
// is gone. gowebdav's RemoveAll replaces a request error with a PathError
// saying status 400, a status no server sent (#269).
func TestRemoveCarriesTheConnectionFailure(t *testing.T) {
	ctx := context.Background()
	for name, call := range map[string]func(*WebDAVDriver) error{
		"Remove":        func(d *WebDAVDriver) error { return d.Remove(ctx, "/a") },
		"RemoveIfMatch": func(d *WebDAVDriver) error { return d.RemoveIfMatch("/a", `"r"`) },
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			server := httptest.NewServer(&dav.Handler{FileSystem: dav.Dir(root), LockSystem: dav.NewMemLS()})
			d := mount(t, server.URL)
			server.Close()

			err := call(d)
			if err == nil {
				t.Fatal("error = nil, want the connection failure")
			}
			if !errors.Is(err, syscall.ECONNREFUSED) {
				t.Errorf("error %v (%T) does not carry the connection failure %v", err, err, syscall.ECONNREFUSED)
			}
			if strings.Contains(err.Error(), "400") {
				t.Errorf("error %v carries status 400, which no server sent", err)
			}
		})
	}
}
