package smb

import (
	"context"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// callbacks records what an observer is told, as text.
type callbacks struct {
	calls []string
	err   error
}

func (c *callbacks) OpStart(op, path string) { c.calls = append(c.calls, "start "+op+path) }

func (c *callbacks) OpEnd(op, path string, err error, _ time.Duration) {
	c.calls, c.err = append(c.calls, "end "+op+path), err
}

// No SMB server runs in this process, so only a refused mount can be observed
// here. TestIntegrationOperationsAreObserved observes the rest.
func TestRefusedMountIsObserved(t *testing.T) {
	seen := &callbacks{}
	err := (&SMBDriver{}).Mount(api.WithObserver(context.Background(), seen), nil)
	if err == nil {
		t.Fatal("a mount without a config succeeded")
	}
	if len(seen.calls) != 2 || seen.calls[0] != "start mount" || seen.calls[1] != "end mount" || seen.err != err {
		t.Errorf("observed %q ending with %v, want a mount ending with %v", seen.calls, seen.err, err)
	}
}
