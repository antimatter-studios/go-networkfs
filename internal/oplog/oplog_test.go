package oplog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/internal/logtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func newLog(t *testing.T, slow time.Duration) (*Log, *logtest.Recorder) {
	recorder := logtest.New(t)
	return New(api.WithSlowThreshold(api.WithLogger(context.Background(), recorder.Logger), slow), "test"), recorder
}

func TestReasonNeverRepeatsTheError(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{nil, "unknown"},
		{errors.New("530 user hunter2 rejected"), "other"},
		{&url.Error{Op: "Post", URL: "http://hunter2/", Err: syscall.ECONNREFUSED}, "connection refused"},
		{&net.DNSError{Name: "hunter2"}, "host not resolved"},
		{fmt.Errorf("hunter2: %w", context.DeadlineExceeded), "timed out"},
		{fmt.Errorf("hunter2: %w", context.Canceled), "cancelled"},
		{fmt.Errorf("hunter2: %w", net.ErrClosed), "connection closed"},
		{fmt.Errorf("hunter2: %w", io.EOF), "connection lost"},
		{errors.New("hunter2: write: broken pipe"), "connection reset"},
	} {
		if got := reason(c.err); got != c.want {
			t.Errorf("reason(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

func TestFailedReconnectIsLogged(t *testing.T) {
	log, recorder := newLog(t, time.Hour)
	refused := errors.New("password hunter2 refused")
	if err := log.Reconnect("stat", io.EOF, func() error { return refused }); err != refused {
		t.Errorf("Reconnect = %v, want connect's own error", err)
	}
	if event := recorder.Want(slog.LevelWarn, "reconnect failed", "test", "stat"); event["reason"] != "other" {
		t.Errorf("reason = %v, want other", event["reason"])
	}
	recorder.WantNone("hunter2")
}

func TestListingTimeLeavesOutTheCallers(t *testing.T) {
	log, recorder := newLog(t, 50*time.Millisecond)
	done, yield := log.TimeListing(func(api.FileInfo) error { time.Sleep(100 * time.Millisecond); return nil })
	_ = yield(api.FileInfo{})
	done()
	if recorder.Text() != "" {
		t.Errorf("a slow caller was logged as a slow listing:\n%s", recorder.Text())
	}
}

func TestZeroThresholdReportsNothingSlow(t *testing.T) {
	log, recorder := newLog(t, 0)
	log.Time("stat")()
	if recorder.Text() != "" {
		t.Errorf("logged:\n%s", recorder.Text())
	}
}

type answers []int

func (a *answers) RoundTrip(*http.Request) (*http.Response, error) {
	status := (*a)[0]
	*a = (*a)[1:]
	if status == 0 {
		return nil, syscall.ECONNRESET
	}
	return &http.Response{StatusCode: status}, nil
}

// Only a request sent again after it failed, by the same operation, is a retry.
func TestRetryTransportLogsOnlyRetries(t *testing.T) {
	log, recorder := newLog(t, time.Hour)
	server := &answers{0, 503, 200, 200, 404, 404}
	transport := log.RetryTransport(server)
	send := func(ctx context.Context) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://host/hunter2", nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = transport.RoundTrip(request)
	}
	op := Background("stat")
	for range 4 {
		send(op) // reset, 503, 200, then a new request
	}
	send(Background("remove"))
	send(Background("remove"))
	events := recorder.Events("retrying")
	if len(events) != 2 {
		t.Fatalf("%d retries logged, want 2:\n%s", len(events), recorder.Text())
	}
	if events[0]["reason"] != "connection reset" || events[0]["attempt"] != 1.0 ||
		events[1]["status"] != 503.0 || events[1]["attempt"] != 2.0 {
		t.Errorf("events:\n%s", recorder.Text())
	}
	recorder.WantNone("hunter2")
}

func TestNilLogIsSafe(t *testing.T) {
	var log *Log
	log.Time("stat")()
	log.Retry("stat", 1, 503, nil, 0)
	log.TokenRefresh("stat", 0, nil)
	done, yield := log.TimeListing(func(api.FileInfo) error { return nil })
	_ = yield(api.FileInfo{})
	done()
	if err := log.Reconnect("stat", io.EOF, func() error { return nil }); err != nil {
		t.Error(err)
	}
	if !strings.Contains(Op(context.Background()), "unknown") {
		t.Error("a context without an operation has a name")
	}
}
