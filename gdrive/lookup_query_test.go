package gdrive

import (
	"context"
	"net/http"
	"testing"
)

// Drive's query syntax needs a backslash and an apostrophe in a name escaped
// with a backslash. The name with both characters, and its query, are the
// example in Google's guide:
// https://developers.google.com/workspace/drive/api/guides/search-files
func TestLookupEscapesTheName(t *testing.T) {
	for _, tc := range []struct {
		about, name, literal string
	}{
		{"apostrophe", `quinn's paper`, `'quinn\'s paper'`},
		{"backslash", `a\b.txt`, `'a\\b.txt'`},
		{"both", `quinn's paper\essay`, `'quinn\'s paper\\essay'`},
		{"backslash before apostrophe", `a\'b`, `'a\\\'b'`},
		{"trailing backslash", `a\`, `'a\\'`},
	} {
		t.Run(tc.about, func(t *testing.T) {
			f := newFakeDrive(t)
			f.json("GET /drive/v3/files", http.StatusOK, `{"files":[{"id":"id-file"}]}`)
			f.json("GET /drive/v3/files/id-file", http.StatusOK,
				`{"name":"file","mimeType":"text/plain","size":"7"}`)
			d := mountFake(t, f)

			if _, err := d.Stat(context.Background(), "/"+tc.name); err != nil {
				t.Fatalf("Stat: %v", err)
			}

			queries := f.listQueries()
			if len(queries) != 1 {
				t.Fatalf("the lookup sent %d queries, want 1: %q", len(queries), queries)
			}
			want := `'root' in parents and name = ` + tc.literal + ` and trashed = false`
			if queries[0] != want {
				t.Errorf("the lookup of %s sent\n  %s\nwant\n  %s", tc.name, queries[0], want)
			}
		})
	}
}
