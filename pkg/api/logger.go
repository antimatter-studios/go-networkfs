package api

import (
	"context"
	"log/slog"
	"time"
)

// DefaultSlowThreshold is how long an operation may take before a mount with
// a logger reports it as slow.
const DefaultSlowThreshold = 5 * time.Second

// WithLogger is a stub: it attaches nothing.
func WithLogger(ctx context.Context, _ *slog.Logger) context.Context { return ctx }

// WithSlowThreshold is a stub: it attaches nothing.
func WithSlowThreshold(ctx context.Context, _ time.Duration) context.Context { return ctx }

// LoggerFromContext is a stub: it always returns a logger that discards.
func LoggerFromContext(context.Context) *slog.Logger { return slog.New(slog.DiscardHandler) }

// SlowThresholdFromContext is a stub: it always returns the default.
func SlowThresholdFromContext(context.Context) time.Duration { return DefaultSlowThreshold }
