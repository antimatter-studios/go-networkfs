//go:build smb_integration

package smb

import (
	"context"
	"log/slog"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/logtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestIntegrationReconnectIsLogged(t *testing.T) {
	config := requireEnv(t)
	log := logtest.New(t)
	d := &SMBDriver{}
	if err := d.Mount(api.WithLogger(context.Background(), log.Logger), config); err != nil {
		t.Fatalf("mount: %v", err)
	}
	defer func() { _ = d.Unmount(context.Background()) }()
	m, release := d.mounts.Acquire()
	_ = m.conn.Close()
	release()
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("ListDir after a drop: %v", err)
	}
	log.Want(slog.LevelWarn, "reconnecting", "smb", "list_dir")
	log.Want(slog.LevelInfo, "reconnected", "smb", "list_dir")
	log.WantNone(config["pass"])
}
