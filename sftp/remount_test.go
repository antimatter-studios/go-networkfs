package sftp

import (
	"net"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

func TestIntegrationRemount(t *testing.T) {
	server := startSFTPServer(t)
	host, port, err := net.SplitHostPort(server.addr)
	if err != nil {
		t.Fatal(err)
	}
	config := map[string]string{
		"host": host, "port": port, "user": "test", "pass": "test", "root": server.rootDir, "insecure_host_key": "true",
	}
	t.Run("idle", func(t *testing.T) {
		streamtest.RemountSession(t, &SFTPDriver{}, config, false)
	})
	t.Run("active", func(t *testing.T) {
		streamtest.RemountSession(t, &SFTPDriver{}, config, true)
	})
	t.Run("unmount idle", func(t *testing.T) {
		streamtest.UnmountSession(t, &SFTPDriver{}, config, false)
	})
	t.Run("unmount active", func(t *testing.T) {
		streamtest.UnmountSession(t, &SFTPDriver{}, config, true)
	})
	t.Run("failure", func(t *testing.T) {
		streamtest.FailedRemount(t, &SFTPDriver{}, config)
	})
}
