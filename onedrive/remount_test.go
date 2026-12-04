package onedrive

import (
	"io"
	"net/http"
	"strings"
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
		case strings.HasSuffix(r.URL.Path, "/content"):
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
