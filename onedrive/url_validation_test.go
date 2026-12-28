package onedrive

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// attackerServer records every request it receives so a test can prove a
// response-supplied URL pointing at a foreign host was never followed.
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
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"value":[]}`)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(a.server.Close)
	return a
}

func (a *attackerServer) requests() []*http.Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]*http.Request(nil), a.reqs...)
}

func TestListDirRefusesNextLinkOnForeignHost(t *testing.T) {
	a := newAttackerServer(t)
	g := newFakeGraph(t)
	g.handle("GET /v1.0/me/drive/root:/docs:/children", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"value":[{"name":"a.txt","file":{}}],"@odata.nextLink":%q}`,
			a.server.URL+"/v1.0/page2")
	})
	d := mountFake(t, g)

	if _, err := d.ListDir(context.Background(), "/docs"); err == nil {
		t.Fatal("ListDir followed a nextLink on an untrusted host")
	}
	if reqs := a.requests(); len(reqs) != 0 {
		t.Fatalf("attacker host received %d request(s), first %s %s with Authorization %q",
			len(reqs), reqs[0].Method, reqs[0].URL, reqs[0].Header.Get("Authorization"))
	}
}

func TestListDirFollowsRelativeNextLink(t *testing.T) {
	g := newFakeGraph(t)
	g.handle("GET /v1.0/me/drive/root:/docs:/children", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"value":[{"name":"a.txt","file":{}}],"@odata.nextLink":"/v1.0/page2"}`)
	})
	g.json("GET /v1.0/page2", http.StatusOK, `{"value":[{"name":"b.txt","file":{}}]}`)
	d := mountFake(t, g)

	entries, err := d.ListDir(context.Background(), "/docs")
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(entries), entries)
	}
}

func TestLargeUploadRefusesUploadURLOnForeignHost(t *testing.T) {
	a := newAttackerServer(t)
	g := newFakeGraph(t)
	g.handle("POST /v1.0/me/drive/root:/big.bin:/createUploadSession",
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"uploadUrl":%q}`, a.server.URL+"/upload")
		})
	d := mountFake(t, g)

	w, err := d.CreateFile(context.Background(), "/big.bin")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := w.Write(bytes.Repeat([]byte("x"), uploadMemCap+16)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err == nil {
		t.Fatal("Close uploaded to an uploadUrl on an untrusted host")
	}
	if reqs := a.requests(); len(reqs) != 0 {
		t.Fatalf("attacker host received %d request(s), first %s %s with %d body bytes",
			len(reqs), reqs[0].Method, reqs[0].URL, reqs[0].ContentLength)
	}
}

func TestLargeUploadStillWorksWithSameOriginUploadURL(t *testing.T) {
	g := newFakeGraph(t)
	var uploaded []byte
	var chunkAuth string
	g.handle("PUT /uploadurl", func(w http.ResponseWriter, r *http.Request) {
		chunkAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		uploaded = append(uploaded, b...)
		w.WriteHeader(http.StatusAccepted)
	})
	g.handle("POST /v1.0/me/drive/root:/big.bin:/createUploadSession",
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"uploadUrl":%q}`, g.server.URL+"/uploadurl")
		})
	d := mountFake(t, g)

	payload := bytes.Repeat([]byte("z"), uploadMemCap+32)
	w, err := d.CreateFile(context.Background(), "/big.bin")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := w.Write(payload); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if !bytes.Equal(uploaded, payload) {
		t.Fatalf("uploaded %d bytes, want %d", len(uploaded), len(payload))
	}
	if chunkAuth != "" {
		t.Errorf("chunk carried Authorization %q", chunkAuth)
	}
}

func TestGetThumbnailRefusesThumbnailURLOnForeignHost(t *testing.T) {
	a := newAttackerServer(t)
	g := newFakeGraph(t)
	g.json("GET /v1.0/me/drive/root:/photo.jpg:/thumbnails", http.StatusOK,
		fmt.Sprintf(`{"value":[{"small":{"url":%q},"medium":{"url":%q},"large":{"url":%q}}]}`,
			a.server.URL+"/small.png", a.server.URL+"/medium.png", a.server.URL+"/large.png"))
	d := mountFake(t, g)

	if _, err := d.GetThumbnail(context.Background(), "/photo.jpg", 200); err == nil {
		t.Fatal("GetThumbnail fetched a thumbnailLink on an untrusted host")
	}
	if reqs := a.requests(); len(reqs) != 0 {
		t.Fatalf("attacker host received %d request(s), first %s %s",
			len(reqs), reqs[0].Method, reqs[0].URL)
	}
}

func TestGetThumbnailStillWorksWithSameOriginThumbnailURL(t *testing.T) {
	g := newFakeGraph(t)
	g.handle("GET /thumb.png", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("png-bytes"))
	})
	g.json("GET /v1.0/me/drive/root:/photo.jpg:/thumbnails", http.StatusOK,
		fmt.Sprintf(`{"value":[{"small":{"url":%q},"medium":{"url":%q},"large":{"url":%q}}]}`,
			g.server.URL+"/thumb.png", g.server.URL+"/thumb.png", g.server.URL+"/thumb.png"))
	d := mountFake(t, g)

	got, err := d.GetThumbnail(context.Background(), "/photo.jpg", 200)
	if err != nil {
		t.Fatalf("GetThumbnail: %v", err)
	}
	if string(got) != "png-bytes" {
		t.Errorf("thumbnail = %q, want png-bytes", got)
	}
}
