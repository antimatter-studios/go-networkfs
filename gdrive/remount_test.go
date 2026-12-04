package gdrive

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

var remountServer = streamtest.HTTPServer{
	Driver: func() api.Driver { return &GDriveDriver{} },
	Config: func(url string) map[string]string {
		return map[string]string{"client_id": "id", "client_secret": "secret", "refresh_token": "refresh", "api_base_url": url}
	},
	Serve: func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Query().Get("alt") == "media":
			return true
		case r.URL.Path == "/token":
			_, _ = io.WriteString(w, `{"access_token":"token"}`)
		case strings.Contains(r.URL.Query().Get("q"), "name ="):
			_, _ = io.WriteString(w, `{"files":[{"id":"file"}]}`)
		case strings.HasSuffix(r.URL.Path, "/files"):
			_, _ = io.WriteString(w, `{"files":[]}`)
		default:
			_, _ = io.WriteString(w, `{"id":"file","mimeType":"text/plain"}`)
		}
		return false
	},
}

func TestRemountClosesConnections(t *testing.T) { streamtest.HTTPRemount(t, remountServer) }

func TestRemountDuringCalls(t *testing.T) { streamtest.HTTPRemountRace(t, remountServer) }

func TestRemountKeepsUploadOnItsServer(t *testing.T) {
	streamtest.HTTPUpload(t, remountServer, func(r *http.Request) bool { return strings.HasPrefix(r.URL.Path, "/upload/") })
}
