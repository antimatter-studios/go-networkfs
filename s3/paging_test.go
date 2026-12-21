package s3

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// listPage is one ListObjectsV2 answer.
type listPage struct {
	keys, prefixes []string
}

// pagedBucket answers listing requests with pages in turn, naming page n's
// successor "t<n+1>", and counts them.
func pagedBucket(t *testing.T, pages []listPage) (*S3Driver, *atomic.Int64) {
	t.Helper()
	var listed atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("list-type") != "2" {
			return // the mount's bucket check
		}
		listed.Add(1)
		n := 0
		if token := query.Get("continuation-token"); token != "" {
			fmt.Sscanf(token, "t%d", &n)
		}
		if n >= len(pages) || query.Get("delimiter") != "/" {
			http.Error(w, "unexpected listing", http.StatusBadRequest)
			return
		}
		var body strings.Builder
		body.WriteString(`<ListBucketResult>`)
		for _, key := range pages[n].keys {
			fmt.Fprintf(&body, `<Contents><Key>%s</Key><Size>3</Size><LastModified>2026-01-02T03:04:05Z</LastModified></Contents>`, key)
		}
		for _, prefix := range pages[n].prefixes {
			fmt.Fprintf(&body, `<CommonPrefixes><Prefix>%s</Prefix></CommonPrefixes>`, prefix)
		}
		if n+1 < len(pages) {
			fmt.Fprintf(&body, `<IsTruncated>true</IsTruncated><NextContinuationToken>t%d</NextContinuationToken>`, n+1)
		}
		body.WriteString(`</ListBucketResult>`)
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, body.String())
	}))
	t.Cleanup(server.Close)
	d := &S3Driver{}
	if err := d.Mount(context.Background(), 1, map[string]string{
		"endpoint": strings.TrimPrefix(server.URL, "http://"), "bucket": "bucket",
		"access_key_id": "key", "secret_access_key": "secret",
		"secure": "false", "use_path_style": "true",
	}); err != nil {
		t.Fatalf("mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background(), 1) })
	return d, &listed
}

func names(entries []api.FileInfo) (out []string) {
	for _, e := range entries {
		name := e.Name
		if e.IsDir {
			name += "/"
		}
		out = append(out, name)
	}
	return out
}

// Pages are merged into key order, and a name that is both a file and a
// directory is listed once, as the file, however far apart the two sort.
func TestListingMergesPagesAndRepeatsNoName(t *testing.T) {
	d, listed := pagedBucket(t, []listPage{
		{keys: []string{"d/", "d/a", "d/a-1"}, prefixes: []string{"d/0/"}},
		{keys: []string{"d/a.txt"}},
		{keys: []string{"d/b"}, prefixes: []string{"d/a/"}},
		{keys: []string{"d/c"}, prefixes: []string{"d/c/", "d/e/"}},
		{prefixes: []string{"d/e/"}},
	})
	entries, err := d.ListDir(context.Background(), 1, "/d")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"0/", "a", "a-1", "a.txt", "b", "c", "e/"}
	if got := names(entries); !slices.Equal(got, want) {
		t.Errorf("listed %v, want %v", got, want)
	}
	if listed.Load() != 5 || entries[1].Path != "/d/a" || entries[1].Size != 3 || entries[1].ModTime == 0 {
		t.Errorf("%d pages, %+v", listed.Load(), entries[1])
	}
}

func TestStoppingAListingRequestsNoFurtherPage(t *testing.T) {
	d, listed := pagedBucket(t, []listPage{{keys: []string{"a", "b"}}, {keys: []string{"c"}}})
	stop := errors.New("stop")
	if err := d.ListDirFunc(context.Background(), 1, "/", func(api.FileInfo) error { return stop }); err != stop {
		t.Fatalf("err = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := d.ListDirFunc(ctx, 1, "/", func(api.FileInfo) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if listed.Load() != 2 {
		t.Errorf("%d pages requested, want one for each listing", listed.Load())
	}
}

func TestListedNamesKeepsOnlyWhatCouldRepeat(t *testing.T) {
	var n listedNames
	for i := range 100_000 {
		if !n.first(fmt.Sprintf("file-%06d", i)) {
			t.Fatalf("file %d taken for a repeat", i)
		}
		if len(n.files) > 1 {
			t.Fatalf("holding %d names after %d files", len(n.files), i)
		}
	}
	for _, c := range []struct {
		rel   string
		first bool
	}{{"g", true}, {"g", false}, {"g-", true}, {"g-.x", true}, {"g-/", false}, {"g/", false}, {"h/", true}, {"h/", false}} {
		if got := n.first(c.rel); got != c.first {
			t.Errorf("first(%q) = %v", c.rel, got)
		}
	}
}
