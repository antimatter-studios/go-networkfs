package s3

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// mountHolding mounts a bucket that holds keys. As S3 does, its server answers
// a DELETE with 204 whether or not the key is there. The returned function
// lists the keys that are left.
func mountHolding(t *testing.T, keys ...string) (*S3Driver, func() []string) {
	t.Helper()
	var mu sync.Mutex
	held := slices.Clone(keys)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		key := strings.TrimPrefix(r.URL.Path, "/bucket/")
		switch request(r) {
		case "HeadBucket":
		case "Head":
			if !slices.Contains(held, key) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("ETag", `"etag"`)
			w.Header().Set("Last-Modified", "Thu, 03 Dec 2026 00:00:00 GMT")
			w.Header().Set("Content-Length", "0")
		case "List":
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated>`)
			for _, k := range held {
				if strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
					fmt.Fprintf(w, `<Contents><Key>%s</Key><Size>0</Size><LastModified>2026-01-02T03:04:05Z</LastModified></Contents>`, k)
				}
			}
			fmt.Fprint(w, `</ListBucketResult>`)
		case "Delete":
			held = slices.DeleteFunc(held, func(k string) bool { return k == key })
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotImplemented)
		}
	}))
	t.Cleanup(server.Close)
	d := &S3Driver{}
	if err := d.Mount(context.Background(), remountServer.Config(server.URL)); err != nil {
		t.Fatalf("mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
	return d, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(held)
	}
}

func TestRemoveOfAMissingPathIsNotFound(t *testing.T) {
	// "nope.txt" and "nope-dir/" share the name's beginning and are not it.
	others := []string{"nope.txt", "nope-dir/child"}
	d, left := mountHolding(t, others...)
	for _, path := range []string{"/nope", "/nope/", "/nope-dir/nope"} {
		if err := d.Remove(context.Background(), path); !errors.Is(err, api.ErrNotFound) {
			t.Errorf("Remove(%q) = %v, want api.ErrNotFound", path, err)
		}
	}
	if got := left(); !slices.Equal(got, others) {
		t.Errorf("keys left = %q, want %q", got, others)
	}
}

func TestSecondRemoveIsNotFound(t *testing.T) {
	for name, key := range map[string]string{"file": "gone", "empty directory": "gone/"} {
		t.Run(name, func(t *testing.T) {
			d, left := mountHolding(t, key)
			if err := d.Remove(context.Background(), "/gone"); err != nil {
				t.Fatalf("first Remove: %v", err)
			}
			if got := left(); len(got) != 0 {
				t.Fatalf("keys left = %q, want none", got)
			}
			if err := d.Remove(context.Background(), "/gone"); !errors.Is(err, api.ErrNotFound) {
				t.Errorf("second Remove = %v, want api.ErrNotFound", err)
			}
		})
	}
}

// A directory with contents exists, with a placeholder or without one: it is
// refused as not empty, never reported as missing.
func TestRemoveOfADirectoryWithContentsIsRefused(t *testing.T) {
	for name, keys := range map[string][]string{
		"implicit":         {"dir/child"},
		"with placeholder": {"dir/", "dir/child"},
	} {
		t.Run(name, func(t *testing.T) {
			d, left := mountHolding(t, keys...)
			err := d.Remove(context.Background(), "/dir")
			if err == nil || errors.Is(err, api.ErrNotFound) || !strings.Contains(err.Error(), "not empty") {
				t.Errorf("Remove = %v, want a refusal of a directory that is not empty", err)
			}
			if got := left(); !slices.Equal(got, keys) {
				t.Errorf("keys left = %q, want %q", got, keys)
			}
		})
	}
}
