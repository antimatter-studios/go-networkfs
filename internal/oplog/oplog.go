// Package oplog writes the events of api.WithLogger for the drivers. Its
// methods take no free text, so that no credential, path or server's answer
// can reach a log.
package oplog

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// Log is one mount's logger. A nil Log logs nothing.
type Log struct {
	logger *slog.Logger
	slow   time.Duration
}

// New returns the log of a mount of driver made with ctx.
func New(ctx context.Context, driver string) *Log {
	return &Log{
		logger: api.LoggerFromContext(ctx).With("driver", driver),
		slow:   api.SlowThresholdFromContext(ctx),
	}
}

func (l *Log) event(level slog.Level, message, op string, attrs ...slog.Attr) {
	if l != nil {
		l.logger.LogAttrs(context.Background(), level, message, append([]slog.Attr{slog.String("op", op)}, attrs...)...)
	}
}

// Time starts timing op. The function it returns ends it, and logs an
// operation slower than the mount's threshold.
func (l *Log) Time(op string) func() {
	start := time.Now()
	return func() { l.timed(op, time.Since(start)) }
}

func (l *Log) timed(op string, took time.Duration) {
	if l != nil && l.slow > 0 && took > l.slow {
		l.event(slog.LevelWarn, "slow operation", op, slog.Duration("duration", took), slog.Duration("threshold", l.slow))
	}
}

// TimeListing is Time for a listing that hands its entries to yield. The time
// spent in the yield it returns is the caller's, and is not counted.
func (l *Log) TimeListing(yield func(api.FileInfo) error) (func(), func(api.FileInfo) error) {
	start := time.Now()
	var yielding time.Duration
	return func() { l.timed("list_dir", time.Since(start)-yielding) },
		func(info api.FileInfo) error {
			began := time.Now()
			defer func() { yielding += time.Since(began) }()
			return yield(info)
		}
}

// Reconnect runs connect because op failed with cause, and logs both ends.
func (l *Log) Reconnect(op string, cause error, connect func() error) error {
	l.event(slog.LevelWarn, "reconnecting", op, slog.String("reason", reason(cause)))
	start := time.Now()
	err := connect()
	took := slog.Duration("duration", time.Since(start))
	if err != nil {
		l.event(slog.LevelWarn, "reconnect failed", op, slog.String("reason", reason(err)), took)
		return err
	}
	l.event(slog.LevelInfo, "reconnected", op, took)
	return nil
}

// Retry logs that a request is about to be sent again after delay, for the
// attempt-th time. status is the refused answer's, or 0 when err ended the
// request without one.
func (l *Log) Retry(op string, attempt, status int, err error, delay time.Duration) {
	attrs := []slog.Attr{slog.Int("attempt", attempt), outcome(status, err)}
	if delay > 0 {
		attrs = append(attrs, slog.Duration("delay", delay))
	}
	l.event(slog.LevelWarn, "retrying", op, attrs...)
}

// TokenRefresh logs how a token refresh ended. status is the refused answer's,
// or 0 when there was none.
func (l *Log) TokenRefresh(op string, status int, err error) {
	if err != nil {
		l.event(slog.LevelWarn, "token refresh failed", op, outcome(status, err))
		return
	}
	l.event(slog.LevelInfo, "token refreshed", op)
}

func outcome(status int, err error) slog.Attr {
	if status != 0 {
		return slog.Int("status", status)
	}
	return slog.String("reason", reason(err))
}

// reason names the kind of err. Its text may repeat what a server said, or a
// user, host or path, so none of it is returned.
func reason(err error) string {
	if err == nil {
		return "unknown"
	}
	var dns *net.DNSError
	var timeout net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.As(err, &dns):
		return "host not resolved"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "timed out"
	case errors.Is(err, net.ErrClosed):
		return "connection closed"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection lost"
	}
	// The protocol libraries do not all wrap the errors they were given.
	text := err.Error()
	for _, known := range []struct{ text, reason string }{
		{"use of closed network connection", "connection closed"},
		{"connection refused", "connection refused"},
		{"connection reset", "connection reset"},
		{"broken pipe", "connection reset"},
		{"session expired", "session expired"},
		{"connection lost", "connection lost"},
		{"EOF", "connection lost"},
		{"i/o timeout", "timed out"},
	} {
		if strings.Contains(text, known.text) {
			return known.reason
		}
	}
	return "other"
}

type operationKey struct{}

// operation is what a context made by WithOp carries.
type operation struct {
	name string

	mu sync.Mutex
	// failed holds the requests whose last answer was a failure.
	failed map[string]failure
}

type failure struct {
	times  int
	status int
	err    error
}

// WithOp names the operation that requests made with ctx belong to.
func WithOp(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, operationKey{}, &operation{name: name, failed: map[string]failure{}})
}

// Background is WithOp for an operation its caller's context does not reach.
func Background(name string) context.Context { return WithOp(context.Background(), name) }

// Op returns the name WithOp gave, or "unknown".
func Op(ctx context.Context) string {
	if op, _ := ctx.Value(operationKey{}).(*operation); op != nil {
		return op.name
	}
	return "unknown"
}

// RetryTransport logs the retries of a client library that retries out of
// sight: the same request sent again by one operation after it failed.
func (l *Log) RetryTransport(base http.RoundTripper) http.RoundTripper {
	return &retryTransport{base: base, log: l}
}

type retryTransport struct {
	base http.RoundTripper
	log  *Log
}

func (t *retryTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	op, _ := request.Context().Value(operationKey{}).(*operation)
	if op == nil {
		return t.base.RoundTrip(request)
	}
	key := request.Method + " " + request.URL.String()
	op.mu.Lock()
	last := op.failed[key]
	op.mu.Unlock()
	if last.times > 0 {
		t.log.Retry(op.name, last.times, last.status, last.err, 0)
	}

	response, err := t.base.RoundTrip(request)
	op.mu.Lock()
	defer op.mu.Unlock()
	switch {
	case err != nil:
		op.failed[key] = failure{times: last.times + 1, err: err}
	case response.StatusCode >= 400:
		op.failed[key] = failure{times: last.times + 1, status: response.StatusCode}
	default:
		delete(op.failed, key)
	}
	return response, err
}
