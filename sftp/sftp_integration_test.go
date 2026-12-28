//go:build sftp_integration

// Integration tests for the SFTP driver against the containerised OpenSSH
// server the test rig runs, rather than the embedded Go server sftp_test.go
// starts.
//
// OpenSSH answers SSH_FX_NO_SUCH_FILE when a regular file is opened as a
// directory. The embedded pkg/sftp server serves an in-memory filesystem and
// does not have to give that answer, so only the real server exercises it.

package sftp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func requireSFTPEnv(t *testing.T) map[string]string {
	t.Helper()
	cfg := map[string]string{
		"host": os.Getenv("SFTP_HOST"),
		"port": os.Getenv("SFTP_PORT"),
		"user": os.Getenv("SFTP_USER"),
		"pass": os.Getenv("SFTP_PASS"),
		"root": "/upload", "insecure_host_key": "true",
	}
	var missing []string
	for _, v := range []string{"SFTP_HOST", "SFTP_PORT", "SFTP_USER", "SFTP_PASS"} {
		if os.Getenv(v) == "" {
			missing = append(missing, v)
		}
	}
	// A failure, not a skip: the sftp_integration tag says there is a server.
	if len(missing) > 0 {
		t.Fatalf("SFTP integration cannot run: %s unset. Run `chore test` (or "+
			"`chore test:integration`), which starts the server and exports them.",
			strings.Join(missing, ", "))
	}
	return cfg
}

// Listing a regular file as a directory must say so. OpenSSH answers the
// same SSH_FX_NO_SUCH_FILE it gives for a missing directory, and telling the
// caller of an existing file that it does not exist is wrong.
func TestIntegrationListFileSaysNotADirectory(t *testing.T) {
	cfg := requireSFTPEnv(t)
	d := &SFTPDriver{}
	if err := d.Mount(context.Background(), cfg); err != nil {
		t.Fatalf("mount: %v", err)
	}
	defer func() { _ = d.Unmount(context.Background()) }()

	ctx := context.Background()
	name := fmt.Sprintf("/gonfs-not-a-dir-%d.txt", time.Now().UnixNano())
	w, err := d.CreateFile(ctx, name)
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := w.Write([]byte("regular file\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	defer func() { _ = d.Remove(ctx, name) }()

	fi, err := d.Stat(ctx, name)
	if err != nil || fi.IsDir {
		t.Fatalf("Stat %q = %+v, %v; want an existing regular file", name, fi, err)
	}

	calls := map[string]func() error{
		"ListDir": func() error {
			_, err := d.ListDir(ctx, name)
			return err
		},
		"ListDirFunc": func() error {
			return d.ListDirFunc(ctx, name, func(api.FileInfo) error { return nil })
		},
	}
	for method, call := range calls {
		t.Run(method, func(t *testing.T) {
			err := call()
			if err == nil {
				t.Fatalf("%s %q succeeded, want an error", method, name)
			}
			if errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s %q error %v matches os.ErrNotExist for an existing file", method, name, err)
			}
			if !strings.Contains(err.Error(), "not a directory") {
				t.Errorf("%s %q error %v does not say the path is not a directory", method, name, err)
			}
		})
	}
}
