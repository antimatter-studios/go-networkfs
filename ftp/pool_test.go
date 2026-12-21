package ftp

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	ftpserver "goftp.io/server/v2"
)

func TestFTPPoolConfigValidation(t *testing.T) {
	d := &FTPDriver{}
	valid := map[string]string{
		"host":               "example.com",
		"pool_size":          "3",
		"keepalive_interval": "15s",
	}
	if err := d.CheckConfig(valid); err != nil {
		t.Errorf("valid pool config refused: %v", err)
	}
	invalid := []map[string]string{
		{"host": "example.com", "pool_size": "0"},
		{"host": "example.com", "pool_size": "-1"},
		{"host": "example.com", "pool_size": "abc"},
		{"host": "example.com", "keepalive_interval": "0s"},
		{"host": "example.com", "keepalive_interval": "-1s"},
		{"host": "example.com", "keepalive_interval": "soon"},
	}
	for _, config := range invalid {
		if err := d.CheckConfig(config); err == nil {
			t.Errorf("config %v was accepted", config)
		}
	}
}

func waitForCondition(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s did not happen", what)
}

func TestIntegrationPoolSizeConfigSetsLimit(t *testing.T) {
	ft := startFTPServer(t)
	d := mountWith(t, ft, map[string]string{"pool_size": "2", "keepalive_interval": "1h"})

	hold := func(name string) io.WriteCloser {
		t.Helper()
		w, err := d.CreateFile(context.Background(), "/"+name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if a, ok := w.(interface{ Abort() error }); ok {
				_ = a.Abort()
			}
		})
		if _, err := io.WriteString(w, "held"); err != nil {
			t.Fatal(err)
		}
		return w
	}
	first := hold("first")
	second := hold("second")

	done := make(chan error, 1)
	go func() {
		_, err := d.ListDir(context.Background(), "/")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("a third operation ran with a pool of two: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if got := ft.sessions.active.Load(); got > 2 {
		t.Errorf("server has %d sessions, want at most 2", got)
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ListDir after a connection came free: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ListDir did not run after a connection came free")
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationIdleConnectionsSendKeepalive(t *testing.T) {
	ft := startFTPServer(t)
	d := mountWith(t, ft, map[string]string{"keepalive_interval": "20ms"})

	waitForCondition(t, "two keepalive commands", func() bool {
		return ft.sessions.commandCount("PWD", "NOOP") >= 2
	})
	if got := ft.sessions.active.Load(); got != 1 {
		t.Errorf("server has %d sessions after keepalives, want 1", got)
	}
	if _, err := d.Stat(context.Background(), "/"); err != nil {
		t.Errorf("Stat after keepalives: %v", err)
	}
}

type rejectKeepaliveCommand struct{}

func (rejectKeepaliveCommand) IsExtend() bool     { return false }
func (rejectKeepaliveCommand) RequireParam() bool { return false }
func (rejectKeepaliveCommand) RequireAuth() bool  { return true }
func (rejectKeepaliveCommand) Execute(sess *ftpserver.Session, _ string) {
	sess.WriteMessage(500, "keepalive rejected")
}

func TestIntegrationKeepaliveDropsRejectedConnection(t *testing.T) {
	commands := make(map[string]ftpserver.Command)
	for name, command := range ftpserver.DefaultCommands() {
		commands[name] = command
	}
	commands["PWD"] = rejectKeepaliveCommand{}
	commands["NOOP"] = rejectKeepaliveCommand{}
	ft := startFTPServerWith(t, commands)
	d := mountWith(t, ft, map[string]string{"keepalive_interval": "20ms"})

	waitForCondition(t, "a rejected keepalive", func() bool {
		return ft.sessions.commandCount("PWD", "NOOP") >= 1
	})
	waitForCondition(t, "the rejected connection to close", func() bool {
		return ft.sessions.active.Load() == 0
	})
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatalf("ListDir after a rejected keepalive: %v", err)
	}
}

func TestIntegrationKeepaliveLeavesActiveTransferAlone(t *testing.T) {
	ft := startFTPServer(t)
	d := mountWith(t, ft, map[string]string{
		"keepalive_interval": "20ms",
		"pool_size":          "2",
	})

	busy, err := d.CreateFile(context.Background(), "/busy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if a, ok := busy.(interface{ Abort() error }); ok {
			_ = a.Abort()
		}
	})
	if _, err := io.WriteString(busy, "before"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ListDir(context.Background(), "/"); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, "a keepalive on an idle connection", func() bool {
		return ft.sessions.commandCount("PWD", "NOOP") >= 1
	})
	if _, err := io.WriteString(busy, " after"); err != nil {
		t.Fatal(err)
	}
	if err := busy.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(ft.rootDir, "busy"))
	if err != nil || string(got) != "before after" {
		t.Errorf("uploaded file = %q, %v", got, err)
	}
}
