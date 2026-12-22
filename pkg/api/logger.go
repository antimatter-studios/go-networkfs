package api

import (
	"context"
	"log/slog"
	"time"
)

// DefaultSlowThreshold is how long an operation may take before a mount with
// a logger reports it as slow.
const DefaultSlowThreshold = 5 * time.Second

type (
	loggerKey        struct{}
	slowThresholdKey struct{}
)

// WithLogger returns a context that attaches logger to the mount made with it,
// by a driver's Mount or by MountManager.Mount. The mount keeps the logger
// until it ends; the contexts of later operations do not change it. Without
// one, or with nil, a mount logs nothing.
//
// These messages are logged, each with the attributes driver and op, and with
// mount when a MountManager made the mount:
//
//	Warn  "reconnecting"          reason
//	Info  "reconnected"           duration
//	Warn  "reconnect failed"      reason, duration
//	Warn  "retrying"              attempt; status or reason; delay when known
//	Info  "token refreshed"
//	Warn  "token refresh failed"  status or reason
//	Warn  "slow operation"        duration, threshold
//
// Messages and attributes never hold a credential, a path, file contents, a
// URL, or the text of an error or of a server's answer. reason is one of a
// fixed set of words.
//
// The logger is called while the driver works, sometimes with the mount's lock
// held: it must be quick, safe for concurrent use, and must not use the mount.
func WithLogger(ctx context.Context, logger *slog.Logger) context.Context {
	return context.WithValue(ctx, loggerKey{}, logger)
}

// WithSlowThreshold sets how long an operation of the mount made with the
// returned context may take before its logger reports it as slow. A threshold
// of zero or less reports none.
func WithSlowThreshold(ctx context.Context, threshold time.Duration) context.Context {
	return context.WithValue(ctx, slowThresholdKey{}, threshold)
}

// LoggerFromContext returns the logger WithLogger attached, for a driver's
// Mount. It is never nil: without one it is a logger that discards.
func LoggerFromContext(ctx context.Context) *slog.Logger {
	if logger, _ := ctx.Value(loggerKey{}).(*slog.Logger); logger != nil {
		return logger
	}
	return slog.New(slog.DiscardHandler)
}

// SlowThresholdFromContext returns the threshold WithSlowThreshold set, or
// DefaultSlowThreshold.
func SlowThresholdFromContext(ctx context.Context) time.Duration {
	if threshold, ok := ctx.Value(slowThresholdKey{}).(time.Duration); ok {
		return threshold
	}
	return DefaultSlowThreshold
}
