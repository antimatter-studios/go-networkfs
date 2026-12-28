package ftp

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestFTPPathsCannotEscapeMountRoot(t *testing.T) {
	ft := startFTPServer(t)
	if err := os.Mkdir(filepath.Join(ft.rootDir, "mountroot"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(ft.rootDir, "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := mountWith(t, ft, map[string]string{"root": "/mountroot"})

	for _, p := range []string{"/../outside.txt", "/a/../../outside.txt"} {
		if r, err := d.OpenFile(context.Background(), p); err == nil {
			_ = r.Close()
			t.Errorf("OpenFile(%q) escaped the mount root", p)
		}
		if _, err := d.Stat(context.Background(), p); err == nil {
			t.Errorf("Stat(%q) escaped the mount root", p)
		}
		if err := d.Remove(context.Background(), p); err == nil {
			t.Errorf("Remove(%q) escaped the mount root", p)
		}
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "secret" {
		t.Fatalf("outside file was changed or removed: %q, %v", got, err)
	}
}
