package gdrive

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func pagedFolder(t *testing.T, second string) (*GDriveDriver, *int) {
	t.Helper()
	f := newFakeDrive(t)
	pages := 0
	f.handle("GET /drive/v3/files", func(w http.ResponseWriter, r *http.Request) {
		pages++
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("pageToken") == "" {
			_, _ = w.Write([]byte(`{"nextPageToken":"two","files":[{"id":"1","name":"a"},{"id":"2","name":"b"}]}`))
			return
		}
		_, _ = w.Write([]byte(second))
	})
	return mountFake(t, f), &pages
}

func TestListingFollowsPagesAndStopsEarly(t *testing.T) {
	d, pages := pagedFolder(t, `{"files":[{"id":"3","name":"c"}]}`)
	entries, err := d.ListDir(context.Background(), 1, "/")
	if err != nil || len(entries) != 3 || entries[2].Path != "/c" || *pages != 2 {
		t.Fatalf("%v, %v after %d pages", entries, err, *pages)
	}
	stop := errors.New("stop")
	*pages = 0
	if err := d.ListDirFunc(context.Background(), 1, "/", func(api.FileInfo) error { return stop }); err != stop || *pages != 1 {
		t.Errorf("stop: %v after %d pages", err, *pages)
	}
	ctx, cancel := context.WithCancel(context.Background())
	*pages = 0
	if err := d.ListDirFunc(ctx, 1, "/", func(api.FileInfo) error { cancel(); return nil }); !errors.Is(err, context.Canceled) || *pages != 1 {
		t.Errorf("cancel: %v after %d pages", err, *pages)
	}
}

func TestListingRefusesARepeatedPageToken(t *testing.T) {
	d, pages := pagedFolder(t, `{"nextPageToken":"two","files":[]}`)
	if entries, err := d.ListDir(context.Background(), 1, "/"); err == nil || entries != nil || *pages != 2 {
		t.Errorf("%v, %v after %d pages", entries, err, *pages)
	}
}
