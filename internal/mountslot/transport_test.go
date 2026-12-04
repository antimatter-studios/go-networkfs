package mountslot

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A default transport the host replaced is used, and never closed.
func TestTransportKeepsTheHostsTransport(t *testing.T) {
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	want := errors.New("the host's transport")
	http.DefaultTransport = roundTripper(func(*http.Request) (*http.Response, error) { return nil, want })
	transport := NewTransport()
	transport.Retire()
	request, err := http.NewRequest(http.MethodGet, "http://example.invalid/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transport.RoundTrip(request); err != want {
		t.Errorf("RoundTrip = %v", err)
	}
	var none *Transport
	none.Retire()
}

func TestRetiredTransportClosesCanceledHTTP2Connection(t *testing.T) {
	t.Run("retire before close", func(t *testing.T) {
		testRetiredTransportClosesCanceledHTTP2Connection(t, true)
	})
	t.Run("retire after close", func(t *testing.T) {
		testRetiredTransportClosesCanceledHTTP2Connection(t, false)
	})
}

func testRetiredTransportClosesCanceledHTTP2Connection(t *testing.T, retireBeforeClose bool) {
	t.Helper()
	closed := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	server.EnableHTTP2 = true
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			close(closed)
		}
	}
	server.StartTLS()
	defer server.Close()

	transport := &Transport{base: server.Client().Transport}
	reader, writer := io.Pipe()
	defer writer.Close()
	release := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, &gatedRequestBody{reader, release})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	// Body.Close can return while the HTTP/2 stream still exists. Keep the
	// request body open until both Body.Close and Retire have returned.
	if retireBeforeClose {
		transport.Retire()
	}
	cancel()
	closeErr := resp.Body.Close()
	if !retireBeforeClose {
		transport.Retire()
	}
	close(release)
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if resp.ProtoMajor != 2 {
		t.Fatalf("protocol = %s, want HTTP/2", resp.Proto)
	}
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("canceled HTTP/2 connection stayed open after retirement")
	}
}

type gatedRequestBody struct {
	*io.PipeReader
	release <-chan struct{}
}

func (b *gatedRequestBody) Close() error {
	select {
	case <-b.release:
	case <-time.After(5 * time.Second):
	}
	return b.PipeReader.Close()
}
