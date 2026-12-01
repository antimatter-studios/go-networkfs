package webdav

import (
	"io"
	"net/http"

	"github.com/studio-b12/gowebdav"
)

// writeUpload uses Write's PUT-first semantics. WriteStream would issue MKCOL
// before PUT, even when a conditional save must never create a parent. The
// operation-local interceptor supplies a fresh body to each PUT, including
// the retries used for authentication and after creating a missing parent.
func writeUpload(client *gowebdav.Client, path string, data *io.SectionReader) error {
	if data.Size() > 0 {
		client.SetInterceptor(func(method string, request *http.Request) {
			if method != http.MethodPut {
				return
			}
			request.GetBody = func() (io.ReadCloser, error) {
				return io.NopCloser(io.NewSectionReader(data, 0, data.Size())), nil
			}
			request.Body, _ = request.GetBody()
			request.ContentLength = data.Size()
		})
	}
	return client.Write(path, nil, 0644)
}
