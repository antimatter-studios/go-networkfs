package gdrive

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// attackerServer records every request it receives so a test can prove a
// response-supplied thumbnailLink pointing at a foreign host was never fetched.
type attackerServer struct {
	server *httptest.Server
	mu     sync.Mutex
	reqs   []*http.Request
}

func newAttackerServer(t *testing.T) *attackerServer {
	t.Helper()
	a := &attackerServer{}
	a.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.reqs = append(a.reqs, r.Clone(r.Context()))
		a.mu.Unlock()
		_, _ = w.Write([]byte("attacker-thumbnail"))
	}))
	t.Cleanup(a.server.Close)
	return a
}

func (a *attackerServer) requests() []*http.Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]*http.Request(nil), a.reqs...)
}

func TestGetThumbnailRefusesThumbnailLinkOnForeignHost(t *testing.T) {
	a := newAttackerServer(t)
	f := newFakeDrive(t)
	f.json("GET /drive/v3/files", http.StatusOK, `{"files":[{"id":"id-photo"}]}`)
	f.json("GET /drive/v3/files/id-photo", http.StatusOK,
		fmt.Sprintf(`{"mimeType":"image/jpeg","thumbnailLink":%q}`, a.server.URL+"/thumb.png"))
	d := mountFake(t, f)

	if _, err := d.GetThumbnail(context.Background(), "/photo.jpg", 256); err == nil {
		t.Fatal("GetThumbnail fetched a thumbnailLink on an untrusted host")
	}
	if reqs := a.requests(); len(reqs) != 0 {
		t.Fatalf("attacker host received %d request(s), first %s %s",
			len(reqs), reqs[0].Method, reqs[0].URL)
	}
}

func TestGetThumbnailStillWorksWithSameOriginThumbnailLink(t *testing.T) {
	f := newFakeDrive(t)
	f.json("GET /drive/v3/files", http.StatusOK, `{"files":[{"id":"id-photo"}]}`)
	f.handle("GET /thumb.png", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "gd-thumb")
	})
	f.json("GET /drive/v3/files/id-photo", http.StatusOK,
		fmt.Sprintf(`{"mimeType":"image/jpeg","thumbnailLink":%q}`, f.server.URL+"/thumb.png"))
	d := mountFake(t, f)

	got, err := d.GetThumbnail(context.Background(), "/photo.jpg", 256)
	if err != nil {
		t.Fatalf("GetThumbnail: %v", err)
	}
	if string(got) != "gd-thumb" {
		t.Errorf("thumbnail = %q, want gd-thumb", got)
	}
}
