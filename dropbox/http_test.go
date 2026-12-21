package dropbox

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type resultTransport struct {
	header string
	body   *resultBody
}

func (r resultTransport) RoundTrip(*http.Request) (*http.Response, error) {
	header := make(http.Header)
	if r.header != "" {
		header.Set("Dropbox-API-Result", r.header)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: r.body}, nil
}

type resultBody struct {
	io.Reader
	closed bool
}

func (b *resultBody) Close() error {
	b.closed = true
	return nil
}

func TestDownloadResultClosesBodyOnInvalidMetadata(t *testing.T) {
	for _, test := range []struct {
		name      string
		header    string
		thumbnail bool
	}{
		{name: "missing"},
		{name: "malformed", header: "{"},
		{name: "null", header: "null"},
		{name: "wrong type", header: `{"size":"large"}`},
		{name: "thumbnail wrong type", header: `{"file_metadata":42}`, thumbnail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := &resultBody{Reader: strings.NewReader("content")}
			original := http.DefaultTransport
			http.DefaultTransport = resultTransport{test.header, body}
			t.Cleanup(func() { http.DefaultTransport = original })
			driver := &DropboxDriver{}
			if err := driver.Mount(context.Background(), 1, map[string]string{"access_token": "test"}); err != nil {
				t.Fatal(err)
			}
			defer driver.Unmount(context.Background(), 1)

			var err error
			if test.thumbnail {
				_, err = driver.GetThumbnail(context.Background(), 1, "/file", 128)
			} else {
				var file io.ReadCloser
				file, err = driver.OpenFile(context.Background(), 1, "/file")
				if file != nil {
					_ = file.Close()
				}
			}
			if err == nil {
				t.Fatal("download accepted invalid metadata")
			}
			if !body.closed {
				t.Fatal("download left the response body open")
			}
		})
	}
}
