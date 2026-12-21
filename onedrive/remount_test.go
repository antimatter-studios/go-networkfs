package onedrive

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

var remountServer = streamtest.HTTPServer{
	Driver: func() api.Driver { return &OneDriveDriver{} },
	Config: func(url string) map[string]string {
		return map[string]string{"client_id": "id", "refresh_token": "refresh", "api_base_url": url}
	},
	Serve: func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/content"):
			return true
		case r.URL.Path == "/token":
			_, _ = io.WriteString(w, `{"access_token":"token","expires_in":3600}`)
		default:
			_, _ = io.WriteString(w, `{"value":[]}`)
		}
		return false
	},
}

func TestRemountClosesConnections(t *testing.T) { streamtest.HTTPRemount(t, remountServer) }

func TestRemountDuringCalls(t *testing.T) { streamtest.HTTPRemountRace(t, remountServer) }

func TestRemountKeepsUploadOnItsServer(t *testing.T) {
	streamtest.HTTPUpload(t, remountServer, func(r *http.Request) bool { return r.Method == http.MethodPut })
}

// A token near its end is renewed by every call, and each renewal replaces
// the refresh token.
func TestConcurrentTokenRefresh(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = io.WriteString(w, `{"access_token":"token","refresh_token":"next","expires_in":1}`)
			return
		}
		_, _ = io.WriteString(w, `{"value":[]}`)
	}))
	defer server.Close()
	driver := remountServer.Driver()
	if err := driver.Mount(context.Background(), 1, remountServer.Config(server.URL)); err != nil {
		t.Fatal(err)
	}
	defer driver.Unmount(context.Background(), 1)
	var calls sync.WaitGroup
	for i := 0; i < 4; i++ {
		calls.Add(1)
		go func() {
			defer calls.Done()
			for range 20 {
				if _, err := driver.ListDir(context.Background(), 1, "/"); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	calls.Wait()
}
