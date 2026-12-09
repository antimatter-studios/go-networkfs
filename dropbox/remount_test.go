package dropbox

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// A Dropbox mount makes no request, so only its config can be refused.
var remountServer = streamtest.HTTPServer{
	Driver: func() api.Driver { return &DropboxDriver{} },
	Config: func(url string) map[string]string {
		return map[string]string{"access_token": "token", "api_base_url": url}
	},
	Refuse: func(config map[string]string) { delete(config, "access_token") },
	Serve: func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/download") {
			w.Header().Set("Dropbox-API-Result", `{"name":"file.txt"}`)
			return true
		}
		if strings.HasSuffix(r.URL.Path, "/upload") {
			_, _ = io.WriteString(w, `{"name":"upload.txt"}`)
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"entries":[],"cursor":"","has_more":false}`)
		return false
	},
}

func TestRemountClosesConnections(t *testing.T) { streamtest.HTTPRemount(t, remountServer) }

func TestRemountKeepsUploadOnItsServer(t *testing.T) {
	streamtest.HTTPUpload(t, remountServer, func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/upload") })
}

func TestRemountDuringCalls(t *testing.T) { streamtest.HTTPRemountRace(t, remountServer) }
