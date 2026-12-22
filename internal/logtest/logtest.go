// Package logtest records what a mount logs, for the drivers' tests.
package logtest

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
)

// Recorder keeps every record of its logger, at every level.
type Recorder struct {
	t      *testing.T
	Logger *slog.Logger

	mu  sync.Mutex
	out bytes.Buffer
}

// New returns a recorder whose logger names the mount "under-test".
func New(t *testing.T) *Recorder {
	r := &Recorder{t: t}
	r.Logger = slog.New(slog.NewJSONHandler(r, &slog.HandlerOptions{Level: slog.LevelDebug})).With("mount", "under-test")
	return r
}

// Write implements io.Writer for the recorder's own handler.
func (r *Recorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out.Write(p)
}

// Text returns everything logged so far.
func (r *Recorder) Text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out.String()
}

// Events returns the records whose message is message.
func (r *Recorder) Events(message string) []map[string]any {
	r.t.Helper()
	var events []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(r.Text()), "\n") {
		if line == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			r.t.Fatalf("log line %q: %v", line, err)
		}
		if event["msg"] == message {
			events = append(events, event)
		}
	}
	return events
}

// Want requires one record of message at level that names the mount, driver
// and operation, and returns it.
func (r *Recorder) Want(level slog.Level, message, driver, op string) map[string]any {
	r.t.Helper()
	events := r.Events(message)
	if len(events) != 1 {
		r.t.Fatalf("%d %q events, want 1; the log:\n%s", len(events), message, r.Text())
	}
	want := map[string]any{"level": level.String(), "mount": "under-test", "driver": driver, "op": op}
	for key, value := range want {
		if events[0][key] != value {
			r.t.Errorf("%q event: %s = %v, want %v", message, key, events[0][key], value)
		}
	}
	return events[0]
}

// WantNone requires that none of the secrets were logged, and that something was.
func (r *Recorder) WantNone(secrets ...string) {
	r.t.Helper()
	text := r.Text()
	if text == "" {
		r.t.Error("nothing was logged, so nothing was checked for secrets")
	}
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			r.t.Errorf("the log contains %q:\n%s", secret, text)
		}
	}
}

// Silent requires that fn writes nothing to standard output, standard error,
// the standard logger or slog's default logger.
func Silent(t *testing.T, fn func()) {
	t.Helper()
	out, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	stdout, stderr, standard := os.Stdout, os.Stderr, log.Writer()
	os.Stdout, os.Stderr = out, out
	log.SetOutput(out) // slog's default logger writes through this one.
	defer func() {
		os.Stdout, os.Stderr = stdout, stderr
		log.SetOutput(standard)
	}()
	fn()
	if _, err := out.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	written, err := io.ReadAll(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(written) > 0 {
		t.Errorf("a mount without a logger wrote:\n%s", written)
	}
}
