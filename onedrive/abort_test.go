package onedrive

import (
	"bytes"
	"os"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// An aborted upload sends nothing and leaves no staging file: the writer has
// no driver here, so anything sent would fail.
func TestAbortedUploadIsNeverSent(t *testing.T) {
	staging := t.TempDir()
	t.Setenv("TMPDIR", staging)
	writer := &uploadWriter{}
	chunk := bytes.Repeat([]byte{0x5a}, 1<<20)
	for range 6 {
		if _, err := writer.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	requireStaged(t, staging, 1)
	if err := api.AbortWrite(writer); err != nil {
		t.Fatalf("abort: %v", err)
	}
	requireStaged(t, staging, 0)
	if err := writer.Close(); err != nil {
		t.Errorf("close after abort: %v", err)
	}
}

func requireStaged(t *testing.T, dir string, want int) {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != want {
		t.Fatalf("%d staging files, want %d", len(files), want)
	}
}
