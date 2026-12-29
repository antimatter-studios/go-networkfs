package gdrive

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// Drive IDs come from the server. A quote in a parent ID must not break out
// of the quoted string in the lookup query.
func TestLookupEscapesTheParentID(t *testing.T) {
	f := newFakeDrive(t)
	f.handle("GET /drive/v3/files", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Query().Get("q"), "name = 'b'") {
			_, _ = w.Write([]byte(`{"files":[{"id":"id-b"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"files":[{"id":"id'quote"}]}`))
	})
	f.json("GET /drive/v3/files/id'quote", http.StatusOK, `{"name":"a","mimeType":"text/plain"}`)
	f.json("GET /drive/v3/files/id-b", http.StatusOK, `{"name":"b","mimeType":"text/plain"}`)
	d := mountFake(t, f)

	if _, err := d.Stat(context.Background(), "/a/b"); err != nil {
		t.Fatalf("Stat: %v", err)
	}
	queries := f.listQueries()
	if len(queries) != 2 {
		t.Fatalf("sent %d queries, want 2: %q", len(queries), queries)
	}
	want := `'id\'quote' in parents and name = 'b' and trashed = false`
	if queries[1] != want {
		t.Errorf("second lookup sent\n  %s\nwant\n  %s", queries[1], want)
	}
}

// A slash or query metacharacter in a returned ID must stay inside the URL
// path segment for that file.
func TestRequestsEscapeTheFileIDInThePath(t *testing.T) {
	f := newFakeDrive(t)
	f.json("GET /drive/v3/files", http.StatusOK, `{"files":[{"id":"id/with/slash"}]}`)
	f.json("GET /drive/v3/files/id/with/slash", http.StatusOK,
		`{"name":"a","mimeType":"text/plain"}`)
	d := mountFake(t, f)

	if _, err := d.Stat(context.Background(), "/a"); err != nil {
		t.Fatalf("Stat: %v", err)
	}
	var metaURI string
	for _, c := range f.calls {
		if c.Method == "GET" && strings.HasPrefix(c.Path, "/drive/v3/files/id/with/slash") {
			metaURI = c.RequestURI
		}
	}
	if !strings.Contains(metaURI, "/drive/v3/files/id%2Fwith%2Fslash?") {
		t.Errorf("file metadata request URI = %q, want the ID escaped as one path segment", metaURI)
	}
}
