package onedrive

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// A first page of two entries names a second, whose body is second with %s
// standing for the second page's own link.
func pagedChildren(t *testing.T, second string) (*OneDriveDriver, func() int) {
	t.Helper()
	g := newFakeGraph(t)
	g.handle("GET /v1.0/me/drive/root/children", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"value":[{"name":"a"},{"name":"b"}],"@odata.nextLink":%q}`, g.server.URL+"/second")
	})
	g.handle("GET /second", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, second, g.server.URL+"/second")
	})
	d := mountFake(t, g)
	mounted := len(g.requests)
	return d, func() int { return len(g.requests) - mounted }
}

func TestListingFollowsPagesAndStopsEarly(t *testing.T) {
	d, requests := pagedChildren(t, `{"value":[{"name":"c"}],"unused":%q}`)
	entries, err := d.ListDir(context.Background(), 1, "/")
	if err != nil || len(entries) != 3 || entries[2].Path != "/c" || requests() != 2 {
		t.Fatalf("%v, %v after %d requests", entries, err, requests())
	}
	stop := errors.New("stop")
	if err := d.ListDirFunc(context.Background(), 1, "/", func(api.FileInfo) error { return stop }); err != stop || requests() != 3 {
		t.Errorf("stop: %v after %d requests", err, requests())
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := d.ListDirFunc(ctx, 1, "/", func(api.FileInfo) error { cancel(); return nil }); !errors.Is(err, context.Canceled) || requests() != 4 {
		t.Errorf("cancel: %v after %d requests", err, requests())
	}
}

func TestListingRefusesARepeatedNextLink(t *testing.T) {
	d, requests := pagedChildren(t, `{"value":[],"@odata.nextLink":%q}`)
	if entries, err := d.ListDir(context.Background(), 1, "/"); err == nil || entries != nil || requests() != 2 {
		t.Errorf("%v, %v after %d requests", entries, err, requests())
	}
}
