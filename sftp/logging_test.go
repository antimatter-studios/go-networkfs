package sftp

import (
	"context"
	"log/slog"
	"net"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/logtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func statAfterDrop(t *testing.T, ctx context.Context, srv *testSFTP) {
	t.Helper()
	host, port, err := net.SplitHostPort(srv.addr)
	if err != nil {
		t.Fatal(err)
	}
	d := &SFTPDriver{}
	config := map[string]string{"host": host, "port": port, "user": "test", "pass": "test", "root": srv.rootDir, "insecure_host_key": "true"}
	if err := d.Mount(ctx, config); err != nil {
		t.Fatalf("mount: %v", err)
	}
	defer func() { _ = d.Unmount(context.Background()) }()
	m, release := d.mounts.Acquire()
	_ = m.sshConn.Close()
	_ = m.client.Wait()
	release()
	if _, err := d.Stat(context.Background(), "/"); err != nil {
		t.Fatalf("Stat after a drop: %v", err)
	}
}

func TestReconnectIsLogged(t *testing.T) {
	log := logtest.New(t)
	statAfterDrop(t, api.WithLogger(context.Background(), log.Logger), startSFTPServer(t))
	log.Want(slog.LevelWarn, "reconnecting", "sftp", "stat")
	log.Want(slog.LevelInfo, "reconnected", "sftp", "stat")
	log.WantNone(`"test"`)
}

func TestReconnectWithoutALoggerIsSilent(t *testing.T) {
	srv := startSFTPServer(t)
	logtest.Silent(t, func() { statAfterDrop(t, context.Background(), srv) })
}
