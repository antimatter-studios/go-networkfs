//go:build smb_integration

package smb

import (
	"strconv"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

func TestIntegrationRemount(t *testing.T) {
	config := requireEnv(t)
	port, err := portFrom(config)
	if err != nil {
		t.Fatal(err)
	}
	config["port"] = strconv.Itoa(port)
	t.Run("idle", func(t *testing.T) {
		streamtest.RemountSession(t, &SMBDriver{}, config, false)
	})
	t.Run("active", func(t *testing.T) {
		streamtest.RemountSession(t, &SMBDriver{}, config, true)
	})
	t.Run("unmount idle", func(t *testing.T) {
		streamtest.UnmountSession(t, &SMBDriver{}, config, false)
	})
	t.Run("unmount active", func(t *testing.T) {
		streamtest.UnmountSession(t, &SMBDriver{}, config, true)
	})
	t.Run("failure", func(t *testing.T) {
		streamtest.FailedRemount(t, &SMBDriver{}, config)
	})
}
