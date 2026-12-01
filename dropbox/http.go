package dropbox

import (
	"io"
	"net/http"
	"path"

	"github.com/antimatter-studios/go-networkfs/internal/bodylimit"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

type uploadBody struct{ *io.SectionReader }

func (*uploadBody) Close() error { return nil }

type sdkTransport struct{ base http.RoundTripper }

func dropboxHTTPClient(client *http.Client, stats *api.MountStats) *http.Client {
	client = api.WrapHTTPClient(client, stats)
	client.Transport = sdkTransport{client.Transport}
	return client
}

func (t sdkTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// The SDK passes the reader to NewRequest, which infers Content-Length
	// only for in-memory reader types.
	if body, ok := req.Body.(*uploadBody); ok {
		req = req.Clone(req.Context())
		req.ContentLength = body.Size()
		if body.Size() == 0 {
			req.Body = http.NoBody
		}
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.Body != nil {
		route := path.Base(req.URL.Path)
		success := resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent
		if !success || (route != "download" && route != "get_thumbnail_v2") {
			// The SDK reads RPC responses and errors in full. Downloads
			// remain streaming and the thumbnail caller has its own cap.
			resp.Body = bodylimit.Limit(resp.Body, bodylimit.Metadata)
		}
	}
	return resp, nil
}
