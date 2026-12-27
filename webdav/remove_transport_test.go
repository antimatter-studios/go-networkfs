package webdav

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"syscall"
	"testing"

	"github.com/studio-b12/gowebdav"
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
			// Closing the test server may close a kept-alive connection under
			// the client, which surfaces as EOF, leave the listener gone,
			// which surfaces as ECONNREFUSED, or send to a closed connection
			// before the FIN is seen, which surfaces as ECONNRESET. Each is
			// the connection's own failure and must survive errors.Is.
			if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("error %v (%T) does not carry the connection failure %v, %v or %v", err, err, syscall.ECONNREFUSED, io.EOF, syscall.ECONNRESET)
			}
			var status gowebdav.StatusError
			if errors.As(err, &status) {
				t.Errorf("error %v carries status %d, which no server sent", err, status.Status)
			}
		})
	}
}
