package s3

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// mountHoldingKeys mounts a bucket that holds keys and answers DELETEs the
// way S3 does, including deleting anything under a key prefix only when the
// caller deletes each object. The returned function reports what is left.
func mountHoldingKeys(t *testing.T, keys ...string) (*S3Driver, func() []string) {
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
			prefix := r.URL.Query().Get("prefix")
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated>`)
			for _, k := range held {
				if strings.HasPrefix(k, prefix) {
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

// Remove of a directory deletes the directory and everything below it.
func TestRemoveDeletesADirectoryTree(t *testing.T) {
	for name, keys := range map[string][]string{
		"implicit":         {"tree/a.txt", "tree/sub/b.txt", "kept.txt"},
		"with placeholder": {"tree/", "tree/a.txt", "tree/sub/b.txt", "kept.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			d, left := mountHoldingKeys(t, keys...)
			if err := d.Remove(context.Background(), "/tree"); err != nil {
				t.Fatalf("Remove(/tree): %v", err)
			}
			if got := left(); !slices.Equal(got, []string{"kept.txt"}) {
				t.Errorf("keys left = %q, want [kept.txt]", got)
			}
		})
	}
}
