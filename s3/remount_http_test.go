package s3

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

var remountServer = streamtest.HTTPServer{
	Driver: func() api.Driver { return &S3Driver{} },
	Config: func(url string) map[string]string {
		return map[string]string{
			"endpoint": strings.TrimPrefix(url, "http://"), "secure": "false", "use_path_style": "true",
			"bucket": "bucket", "access_key_id": "key", "secret_access_key": "secret",
		}
	},
	Serve: func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasSuffix(r.URL.Path, "/file.txt"):
			w.Header().Set("ETag", `"etag"`)
			w.Header().Set("Last-Modified", "Thu, 03 Dec 2026 00:00:00 GMT")
			w.Header().Set("Content-Length", "34")
			return r.Method == http.MethodGet
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
		case r.Method == http.MethodPut:
			w.Header().Set("ETag", `"etag"`)
		}
		return false
	},
}

func TestRemountClosesConnections(t *testing.T) { streamtest.HTTPRemount(t, remountServer) }

func TestRemountKeepsUploadOnItsServer(t *testing.T) {
	streamtest.HTTPUpload(t, remountServer, func(r *http.Request) bool { return r.Method == http.MethodPut })
}
