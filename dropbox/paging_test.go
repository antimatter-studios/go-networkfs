package dropbox

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// pagedFolder answers list_folder with two entries and more to come, and
// list_folder/continue with rest.
func pagedFolder(t *testing.T, status int, rest string) (*DropboxDriver, *[]string) {
	t.Helper()
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/files/list_folder"):
			routes = append(routes, "first")
			_, _ = io.WriteString(w, `{"entries":[{".tag":"folder","name":"a","id":"id:a"},`+
				`{".tag":"folder","name":"b","id":"id:b"}],"cursor":"c1","has_more":true}`)
		case strings.HasSuffix(r.URL.Path, "/files/list_folder/continue"):
			routes = append(routes, "continue "+string(body))
			w.WriteHeader(status)
			_, _ = io.WriteString(w, rest)
		default:
			http.Error(w, `{"error_summary":"unknown_route"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	d := &DropboxDriver{}
	if err := d.Mount(context.Background(), 1, map[string]string{"access_token": "t", "api_base_url": server.URL}); err != nil {
		t.Fatalf("mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background(), 1) })
	routes = nil
	return d, &routes
}

// A folder longer than one page is listed whole, by following the cursor.
func TestListingFollowsTheCursor(t *testing.T) {
	d, routes := pagedFolder(t, http.StatusOK, `{"entries":[{".tag":"folder","name":"c","id":"id:c"}],"cursor":"c2","has_more":false}`)
	entries, err := d.ListDir(context.Background(), 1, "/dir")
	if err != nil || len(entries) != 3 || entries[2].Path != "/dir/c" {
		t.Fatalf("%v, %v", entries, err)
	}
	if len(*routes) != 2 || !strings.Contains((*routes)[1], `"c1"`) {
		t.Errorf("requests: %v", *routes)
	}
}

func TestStoppingAListingFollowsNoCursor(t *testing.T) {
	d, routes := pagedFolder(t, http.StatusOK, `{"entries":[],"cursor":"c2","has_more":false}`)
	stop := errors.New("stop")
	if err := d.ListDirFunc(context.Background(), 1, "/", func(api.FileInfo) error { return stop }); err != stop {
		t.Fatalf("stop: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := d.ListDirFunc(ctx, 1, "/", func(api.FileInfo) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if len(*routes) != 2 {
		t.Errorf("requests: %v", *routes)
	}
}

func TestListingReportsAFailedPage(t *testing.T) {
	d, _ := pagedFolder(t, http.StatusConflict, `{"error_summary":"reset/","error":{".tag":"reset"}}`)
	seen := 0
	err := d.ListDirFunc(context.Background(), 1, "/", func(api.FileInfo) error { seen++; return nil })
	if err == nil || seen != 2 {
		t.Errorf("%v after %d entries", err, seen)
	}
	if entries, err := d.ListDir(context.Background(), 1, "/"); err == nil || entries != nil {
		t.Errorf("%v, %v", entries, err)
	}
}
