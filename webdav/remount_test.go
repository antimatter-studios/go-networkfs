package webdav

import (
	"io"
	"net/http"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

var remountServer = streamtest.HTTPServer{
	Driver: func() api.Driver { return &WebDAVDriver{} },
	Config: func(url string) map[string]string { return map[string]string{"url": url} },
	Serve: func(w http.ResponseWriter, r *http.Request) bool {
		switch r.Method {
		case http.MethodGet:
			return true
		case "PROPFIND":
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, `<D:multistatus xmlns:D="DAV:"><D:response><D:href>/</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`)
		case http.MethodPut, "MOVE":
			w.WriteHeader(http.StatusCreated)
		}
		return false
	},
}

func TestRemountClosesConnections(t *testing.T) { streamtest.HTTPRemount(t, remountServer) }

func TestRemountKeepsUploadOnItsServer(t *testing.T) {
	streamtest.HTTPUpload(t, remountServer, func(r *http.Request) bool { return r.Method == http.MethodPut || r.Method == "MOVE" })
}

func TestRemountDuringCalls(t *testing.T) { streamtest.HTTPRemountRace(t, remountServer) }
