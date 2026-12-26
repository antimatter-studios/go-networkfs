//go:build smb_integration

package smb

import (
	"context"
	"io"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

func TestIntegrationOperationsAreObserved(t *testing.T) {
	config := requireEnv(t)
	d := mountIntegration(t)
	path := uniquePath(t) + ".txt"
	w, err := d.CreateFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, "contents of the file"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Remove(context.Background(), path) })
	streamtest.Observer(t, &SMBDriver{}, config, path)
}
