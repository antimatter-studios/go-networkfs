package webdav

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// brokenAnswers are PROPFIND answers that describe no resource that can be
// believed: cut short, unreadable, or naming nothing.
func brokenAnswers() map[string]http.HandlerFunc {
	file := davResponse("/a", false)
	multistatus := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, body)
		}
	}
	return map[string]http.HandlerFunc{
		"is empty":                       multistatus(""),
		"names no resource":              multistatus(multistatusOpen + multistatusEnd),
		"ends inside the first element":  multistatus(multistatusOpen[:30]),
		"ends before the resource":       multistatus(multistatusOpen),
		"ends inside the resource":       multistatus(multistatusOpen + file[:len(file)/2]),
		"ends after the resource":        multistatus(multistatusOpen + file),
		"is not XML":                     multistatus("<html><body>proxy error"),
		"has a mismatched element":       multistatus(multistatusOpen + "</D:wrong>" + multistatusEnd),
		"declares an unreadable charset": multistatus(strings.Replace(multistatusOpen, `"1.0"`, `"1.0" encoding="x-unknown"`, 1) + file + multistatusEnd),
		"describes no property": multistatus(multistatusOpen + `<D:response><D:href>/a</D:href><D:propstat><D:prop/>` +
			`<D:status>HTTP/1.1 403 Forbidden</D:status></D:propstat></D:response>` + multistatusEnd),
		"loses its connection": func(w http.ResponseWriter, _ *http.Request) {
			connection, buffered, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer connection.Close()
			body := multistatusOpen + file[:len(file)/2]
			fmt.Fprintf(buffered, "HTTP/1.1 207 Multi-Status\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
				len(body)+1000, body)
			_ = buffered.Flush()
		},
	}
}

// ordinary fails the test unless err is the failure of a request, reached
// without a panic: the driver's recover turns one into an error that says so.
func ordinary(t *testing.T, err error) {
	t.Helper()
	var path *os.PathError
	switch {
	case err == nil:
		t.Error("no error")
	case strings.Contains(err.Error(), "panic"):
		t.Errorf("reached the recover: %v", err)
	case !errors.As(err, &path):
		t.Errorf("not a failed request: %#v", err)
	}
}

func TestStatOfABrokenAnswerFailsWithoutPanicking(t *testing.T) {
	for name, answer := range brokenAnswers() {
		t.Run(name, func(t *testing.T) {
			info, err := listingServer(t, answer).Stat(context.Background(), 1, "/a")
			ordinary(t, err)
			if info != (api.FileInfo{}) {
				t.Errorf("a failed Stat returned %+v", info)
			}
		})
	}
}

// Mkdir confirms what it made with the same request.
func TestMkdirConfirmedByABrokenAnswerFailsWithoutPanicking(t *testing.T) {
	for name, answer := range brokenAnswers() {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case "MKCOL":
					w.WriteHeader(http.StatusCreated)
				case "PROPFIND":
					answer(w, r)
				}
			}))
			defer server.Close()
			ordinary(t, mount(t, server.URL).Mkdir(context.Background(), 1, "/a"))
		})
	}
}

// A conditional rename asks whether a resource is there, and a conditional
// save for its upload's revision. A broken answer says neither.
func TestBrokenAnswerIsNeitherAResourceNorARevision(t *testing.T) {
	for name, answer := range brokenAnswers() {
		t.Run(name, func(t *testing.T) {
			d := listingServer(t, answer)
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("panicked: %v", r)
				}
			}()
			m, release := d.mounts.Acquire()
			defer release()
			if m.exists("/a") {
				t.Error("the resource was taken to exist")
			}
			if revision := m.uploadRevision("/a"); revision != "" {
				t.Errorf("revision %q", revision)
			}
		})
	}
}
