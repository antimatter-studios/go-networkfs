package mountslot

import (
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Transport is one mount's HTTP connections. Unlike http.DefaultTransport's,
// they can be closed without touching another mount's.
type Transport struct {
	base    http.RoundTripper
	retired atomic.Bool
}

// NewTransport returns a transport set up as http.DefaultTransport is.
func NewTransport() *Transport {
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		return &Transport{base: base.Clone()}
	}
	// A host that replaced the default transport keeps its own connections.
	return &Transport{base: http.DefaultTransport}
}

// Retire closes the idle connections now, and the others as their requests
// finish. Requests made later still work, and leave no connection behind. A
// nil Transport has nothing to close.
func (t *Transport) Retire() {
	if t != nil {
		t.retired.Store(true)
		t.sweepIdle()
	}
}

func (t *Transport) requestDone() {
	if t.retired.Load() {
		t.sweepIdle()
	}
}

func (t *Transport) sweepIdle() {
	if base, ok := t.base.(*http.Transport); ok {
		base.CloseIdleConnections()
		// HTTP/2 cancellation can return before the transport removes the
		// stream. Sweep again after its asynchronous cleanup. A stream that
		// outlasts this retry is still subject to the transport's idle timeout.
		time.AfterFunc(100*time.Millisecond, base.CloseIdleConnections)
	}
}

func (t *Transport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err != nil {
		t.requestDone()
		return response, err
	}
	if response.Body != nil && response.StatusCode != http.StatusSwitchingProtocols {
		response.Body = &responseBody{ReadCloser: response.Body, done: t.requestDone}
	}
	return response, nil
}

// responseBody calls done when its response is finished with.
type responseBody struct {
	io.ReadCloser
	done func()
	once sync.Once
}

func (b *responseBody) Close() error {
	defer b.once.Do(b.done)
	return b.ReadCloser.Close()
}
