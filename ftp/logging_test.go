package ftp

import (
	"context"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/internal/logtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func mountContext(t *testing.T, ctx context.Context, ft *testFTP) *FTPDriver {
	t.Helper()
	host, port, err := net.SplitHostPort(ft.addr)
	if err != nil {
		t.Fatal(err)
	}
	d := &FTPDriver{}
	if err := d.Mount(ctx, map[string]string{"host": host, "port": port, "user": "admin", "pass": "admin"}); err != nil {
		t.Fatalf("mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
	return d
}

func listAfterDrop(t *testing.T, d *FTPDriver) {
	t.Helper()
	if err := d.client.Close(); err != nil {
		t.Fatalf("drop the connection: %v", err)
	}
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("ListDir after a drop: %v", err)
	}
}

func TestReconnectIsLogged(t *testing.T) {
	log := logtest.New(t)
	d := mountContext(t, api.WithLogger(context.Background(), log.Logger), startFTPServer(t))
	listAfterDrop(t, d)
	if event := log.Want(slog.LevelWarn, "reconnecting", "ftp", "list_dir"); event["reason"] != "connection closed" {
		t.Errorf("reason = %v, want connection closed", event["reason"])
	}
	log.Want(slog.LevelInfo, "reconnected", "ftp", "list_dir")
	log.WantNone("admin")
}

func TestReconnectWithoutALoggerIsSilent(t *testing.T) {
	ft := startFTPServer(t)
	logtest.Silent(t, func() { listAfterDrop(t, mountContext(t, context.Background(), ft)) })
}

func TestSlowOperationIsLogged(t *testing.T) {
	log := logtest.New(t)
	ctx := api.WithSlowThreshold(api.WithLogger(context.Background(), log.Logger), time.Nanosecond)
	d := mountContext(t, ctx, startFTPServer(t))
	log.Want(slog.LevelWarn, "slow operation", "ftp", "mount")
	if _, err := d.Stat(context.Background(), "/secret-name"); err == nil {
		t.Fatal("Stat found a file that does not exist")
	}
	events := log.Events("slow operation")
	if len(events) != 2 || events[1]["op"] != "stat" || events[1]["duration"] == nil || events[1]["threshold"] == nil {
		t.Errorf("no slow stat with its duration and threshold:\n%s", log.Text())
	}
	log.WantNone("admin", "secret-name")
}

func TestFastOperationIsNotLogged(t *testing.T) {
	log := logtest.New(t)
	ctx := api.WithSlowThreshold(api.WithLogger(context.Background(), log.Logger), time.Hour)
	d := mountContext(t, ctx, startFTPServer(t))
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatal(err)
	}
	if log.Text() != "" {
		t.Errorf("a fast listing was logged:\n%s", log.Text())
	}
}
