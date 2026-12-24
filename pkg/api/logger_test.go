package api

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// loggingDriver logs one event when it is mounted.
type loggingDriver struct{ Driver }

func (loggingDriver) Mount(ctx context.Context, _ map[string]string) error {
	LoggerFromContext(ctx).Info("mounting")
	return nil
}

func TestLoggerTravelsInTheContext(t *testing.T) {
	var out bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&out, nil))
	ctx := WithSlowThreshold(WithLogger(context.Background(), logger), time.Minute)
	if got := LoggerFromContext(ctx); got != logger {
		t.Errorf("LoggerFromContext = %p, want the attached logger %p", got, logger)
	}
	if got := SlowThresholdFromContext(ctx); got != time.Minute {
		t.Errorf("SlowThresholdFromContext = %v, want 1m", got)
	}
}

// A context without a logger, or with a nil one, gives one that is safe to use
// and enabled at no level.
func TestLoggerDefaultsToDiscarding(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"none": context.Background(),
		"nil":  WithLogger(context.Background(), nil),
	} {
		logger := LoggerFromContext(ctx)
		if logger == nil {
			t.Fatalf("%s: LoggerFromContext = nil", name)
		}
		if logger.Enabled(ctx, slog.LevelError) {
			t.Errorf("%s: the default logger is enabled", name)
		}
		if got := SlowThresholdFromContext(ctx); got != DefaultSlowThreshold {
			t.Errorf("%s: SlowThresholdFromContext = %v, want %v", name, got, DefaultSlowThreshold)
		}
	}
}

func TestMountManagerNamesTheMountInItsLog(t *testing.T) {
	const driverType = 9193
	RegisterDriver(driverType, func() Driver { return loggingDriver{} })
	defer delete(registry, driverType)
	var out bytes.Buffer
	ctx := WithLogger(context.Background(), slog.New(slog.NewTextHandler(&out, nil)))
	if err := NewMountManager().Mount(ctx, 7, driverType, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "msg=mounting mount=7") {
		t.Errorf("the log does not name mount 7: %q", out.String())
	}
}
