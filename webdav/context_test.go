package webdav

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/webdav"
)

// TestContextCancellationAbortsBlockedOperations proves that cancelling a
// context aborts a blocked Stat, ListDir and OpenFile instead of waiting for
// the server to answer, and that the mount is still usable afterwards.
func TestContextCancellationAbortsBlockedOperations(t *testing.T) {
	rootDir := t.TempDir()
	handler := &webdav.Handler{
		FileSystem: webdav.Dir(rootDir),
		LockSystem: webdav.NewMemLS(),
	}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "blocked") {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	d := &WebDAVDriver{}
	if err := d.Mount(context.Background(), 1, map[string]string{"url": srv.URL}); err != nil {
		t.Fatalf("Mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background(), 1) })

	call := func(t *testing.T, name string, op func(context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- op(ctx) }()
		select {
		case err := <-done:
			t.Fatalf("%s returned before cancellation: %v", name, err)
		case <-time.After(50 * time.Millisecond):
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s error = %v, want errors.Is(err, context.Canceled)", name, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s did not return promptly after cancellation", name)
		}
	}

	call(t, "Stat", func(ctx context.Context) error {
		_, err := d.Stat(ctx, 1, "/blocked")
		return err
	})
	call(t, "ListDir", func(ctx context.Context) error {
		_, err := d.ListDir(ctx, 1, "/blocked")
		return err
	})
	call(t, "OpenFile", func(ctx context.Context) error {
		rc, err := d.OpenFile(ctx, 1, "/blocked")
		if rc != nil {
			rc.Close()
		}
		return err
	})

	if _, err := d.Stat(context.Background(), 1, "/"); err != nil {
		t.Fatalf("mount unusable after cancellation: %v", err)
	}
}
