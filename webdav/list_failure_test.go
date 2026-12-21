package webdav

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	multistatusOpen = `<?xml version="1.0"?><D:multistatus xmlns:D="DAV:">`
	multistatusEnd  = `</D:multistatus>`
)

// davResponse is one resource of a listing: a collection, or a file of 7 bytes.
func davResponse(href string, collection bool) string {
	kind := ""
	if collection {
		kind = "<D:collection/>"
	}
	return fmt.Sprintf(`<D:response><D:href>%s</D:href><D:propstat><D:prop><D:resourcetype>%s</D:resourcetype>`+
		`<D:getcontentlength>7</D:getcontentlength></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`,
		href, kind)
}

// listingServer answers a mount's OPTIONS and hands every PROPFIND to answer.
func listingServer(t *testing.T, answer http.HandlerFunc) *WebDAVDriver {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PROPFIND" {
			answer(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return mount(t, server.URL)
}

// A listing the server did not finish, or that cannot be read, is an error and
// no entries: never the part that arrived, taken for the whole directory
// (#152).
func TestListDirFailsOnAListingCutShort(t *testing.T) {
	self := davResponse("/", true)
	a, b := davResponse("/a", false), davResponse("/b", false)
	multistatus := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, body)
		}
	}
	// broken promises more than it sends and closes the connection.
	broken := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			connection, buffered, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer connection.Close()
			fmt.Fprintf(buffered, "HTTP/1.1 207 Multi-Status\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
				len(body)+1000, body)
			_ = buffered.Flush()
		}
	}
	for name, answer := range map[string]http.HandlerFunc{
		"ends between two entries":       multistatus(multistatusOpen + self + a),
		"ends inside an entry":           multistatus(multistatusOpen + self + a + b[:len(b)/2]),
		"ends after the directory":       multistatus(multistatusOpen + self),
		"ends inside the first element":  multistatus(multistatusOpen[:30]),
		"is empty":                       multistatus(""),
		"names no resource":              multistatus(multistatusOpen + multistatusEnd),
		"is not XML":                     multistatus("<html><body>proxy error"),
		"has a mismatched element":       multistatus(multistatusOpen + self + a + "</D:wrong>" + multistatusEnd),
		"declares an unreadable charset": multistatus(strings.Replace(multistatusOpen, `"1.0"`, `"1.0" encoding="x-unknown"`, 1) + self + multistatusEnd),
		"loses its connection":           broken(multistatusOpen + self + a),
	} {
		t.Run(name, func(t *testing.T) {
			entries, err := listingServer(t, answer).ListDir(context.Background(), 1, "/")
			if err == nil {
				t.Errorf("listed %d entries with no error", len(entries))
			}
			if entries != nil {
				t.Errorf("a failed listing returned %d entries", len(entries))
			}
		})
	}
}

// A whole answer still lists, and an empty directory is an empty list rather
// than none: the C exports marshal it as [], not null.
func TestListDirOfAWholeAnswer(t *testing.T) {
	for want, body := range map[int]string{
		0: davResponse("/", true),
		2: davResponse("/", true) + davResponse("/a", false) + davResponse("/b/", true),
	} {
		d := listingServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, multistatusOpen+body+multistatusEnd)
		})
		entries, err := d.ListDir(context.Background(), 1, "/")
		if err != nil || entries == nil || len(entries) != want {
			t.Errorf("want %d entries: %#v, %v", want, entries, err)
		}
	}
}

// A server that cannot be reached is an error.
func TestListDirFailsWithoutAServer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	go func() { _ = server.Serve(listener) }()
	d := mount(t, "http://"+listener.Addr().String())
	_ = server.Close()
	if entries, err := d.ListDir(context.Background(), 1, "/"); err == nil || entries != nil {
		t.Errorf("%#v, %v", entries, err)
	}
}
