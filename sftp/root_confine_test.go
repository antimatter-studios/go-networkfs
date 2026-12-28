package sftp

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func mountAtRoot(t *testing.T, srv *testSFTP, root string) *SFTPDriver {
	t.Helper()
	host, port, err := net.SplitHostPort(srv.addr)
	if err != nil {
		t.Fatal(err)
	}
	d := &SFTPDriver{}
	cfg := map[string]string{
		"host": host, "port": port, "user": "test", "pass": "test",
		"root": root, "insecure_host_key": "true",
	}
	if err := d.Mount(context.Background(), cfg); err != nil {
		t.Fatalf("mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
	return d
}

func TestSFTPPathsCannotEscapeMountRoot(t *testing.T) {
	srv := startSFTPServer(t)
	mountRoot := filepath.Join(srv.rootDir, "mountroot")
	if err := os.MkdirAll(filepath.Join(mountRoot, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(srv.rootDir, "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideDir := filepath.Join(srv.rootDir, "outside-dir")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside.txt", filepath.Join(mountRoot, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside-dir", filepath.Join(mountRoot, "sub", "dirlink")); err != nil {
		t.Fatal(err)
	}
	d := mountAtRoot(t, srv, mountRoot)

	for _, p := range []string{"/../outside.txt", "/sub/../../outside.txt"} {
		if r, err := d.OpenFile(context.Background(), p); err == nil {
			_ = r.Close()
			t.Errorf("OpenFile(%q) escaped the mount root", p)
		}
		if _, err := d.Stat(context.Background(), p); err == nil {
			t.Errorf("Stat(%q) escaped the mount root", p)
		}
		if _, err := d.ListDir(context.Background(), p); err == nil {
			t.Errorf("ListDir(%q) escaped the mount root", p)
		}
	}
	if r, err := d.OpenFile(context.Background(), "/link"); err == nil {
		_ = r.Close()
		t.Error("OpenFile through a symlink escaping the mount root succeeded")
	}
	if r, err := d.OpenFile(context.Background(), "/sub/dirlink/keep.txt"); err == nil {
		_ = r.Close()
		t.Error("OpenFile through a directory symlink escaping the mount root succeeded")
	}
	if err := d.Remove(context.Background(), "/../outside.txt"); err == nil {
		t.Error("Remove escaped the mount root")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("outside file was removed: %v", err)
	}
	if err := d.Remove(context.Background(), "/sub"); err != nil {
		t.Fatalf("Remove(/sub): %v", err)
	}
	if _, err := os.Stat(filepath.Join(outsideDir, "keep.txt")); err != nil {
		t.Errorf("recursive Remove followed a symlink outside the mount root: %v", err)
	}
}
