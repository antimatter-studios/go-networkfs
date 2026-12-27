package webdav

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// Remove of a path that does not exist is api.ErrNotFound, never success
// (#265). The server is golang.org/x/net/webdav, which is not ours.
func TestRemoveOfAMissingPathIsNotFound(t *testing.T) {
	server := startSlashRedirectServer(t)
	server.mkdirAll(t, "kept")
	d := mount(t, server.URL)

	for _, path := range []string{"/nope", "/nope/", "/kept/nope", "/no/such/parent"} {
		if err := d.Remove(context.Background(), path); !errors.Is(err, api.ErrNotFound) {
			t.Errorf("Remove(%q) = %v, want api.ErrNotFound", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(server.root, "kept")); err != nil {
		t.Errorf("removing missing paths touched /kept: %v", err)
	}
}

// Remove of a directory deletes the directory and everything below it.
func TestRemoveDeletesADirectoryTree(t *testing.T) {
	server := startSlashRedirectServer(t)
	server.mkdirAll(t, "tree/sub")
	if err := os.WriteFile(filepath.Join(server.root, "tree", "sub", "file.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(server.root, "kept"), 0700); err != nil {
		t.Fatal(err)
	}
	d := mount(t, server.URL)

	if err := d.Remove(context.Background(), "/tree"); err != nil {
		t.Fatalf("Remove(/tree): %v", err)
	}
	if _, err := os.Stat(filepath.Join(server.root, "tree")); !os.IsNotExist(err) {
		t.Errorf("the directory tree is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(server.root, "kept")); err != nil {
		t.Errorf("Remove touched /kept: %v", err)
	}
}

func TestSecondRemoveIsNotFound(t *testing.T) {
	server := startSlashRedirectServer(t)
	server.mkdirAll(t, "dir")
	if err := os.WriteFile(filepath.Join(server.root, "file.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	d := mount(t, server.URL)

	for _, path := range []string{"/file.txt", "/dir"} {
		if err := d.Remove(context.Background(), path); err != nil {
			t.Errorf("Remove(%q): %v", path, err)
		}
		if err := d.Remove(context.Background(), path); !errors.Is(err, api.ErrNotFound) {
			t.Errorf("second Remove(%q) = %v, want api.ErrNotFound", path, err)
		}
	}
}

// A DELETE the server refused, or never answered, is an error of its own. The
// server answers 404 to everything after the first DELETE, so a second try
// cannot turn the refusal into a missing path or a success.
func TestRemoveReportsARefusedDelete(t *testing.T) {
	for name, refuse := range map[string]http.HandlerFunc{
		"403": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
		"423": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusLocked) },
		"500": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"no answer": func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		},
	} {
		t.Run(name, func(t *testing.T) {
			deletes := make(chan struct{}, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodDelete {
					return
				}
				select {
				case deletes <- struct{}{}:
					refuse(w, r)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)

			err := mount(t, server.URL).Remove(context.Background(), "/file.txt")
			if err == nil || errors.Is(err, api.ErrNotFound) {
				t.Errorf("Remove = %v, want the failure of the DELETE", err)
			}
		})
	}
}
