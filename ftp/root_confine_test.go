package ftp

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	ftpserver "goftp.io/server/v2"
	"goftp.io/server/v2/driver/file"
)

// symlinkMLSD reports symlinks with their targets in MLSD, as a standards
// FTP server does. The test server's default MLSD reports the mode from its
// Perm implementation, which loses the symlink bit and target.
type symlinkMLSD struct{}

func (symlinkMLSD) IsExtend() bool     { return false }
func (symlinkMLSD) RequireParam() bool { return false }
func (symlinkMLSD) RequireAuth() bool  { return true }

func (symlinkMLSD) Execute(sess *ftpserver.Session, param string) {
	drv, ok := sess.Server().Options.Driver.(*file.Driver)
	if !ok {
		sess.WriteMessage(550, "unsupported driver")
		return
	}
	full := filepath.Join(drv.RootPath, filepath.FromSlash(sess.BuildPath(param)))
	entries, err := os.ReadDir(full)
	if err != nil {
		sess.WriteMessage(550, "directory not found")
		return
	}
	var out bytes.Buffer
	for _, entry := range entries {
		info, err := os.Lstat(filepath.Join(full, entry.Name()))
		if err != nil {
			continue
		}
		typ := "file"
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(filepath.Join(full, entry.Name()))
			if err != nil {
				sess.WriteMessage(550, "symlink target unreadable")
				return
			}
			typ = "OS.unix=slink:" + target
		case info.IsDir():
			typ = "dir"
		}
		fmt.Fprintf(&out, "Type=%s;Modify=%s;Size=%d; %s\r\n",
			typ, info.ModTime().UTC().Format("20060102150405"), info.Size(), entry.Name())
	}
	sess.WriteMessage(150, "Opening ASCII mode data connection for file list")
	data := sess.DataConn()
	if data == nil {
		sess.WriteMessage(425, "no data connection")
		return
	}
	_, _ = data.Write(out.Bytes())
	_ = data.Close()
	sess.WriteMessage(226, "transfer complete")
}

func startSymlinkFTPServer(t *testing.T) *testFTP {
	t.Helper()
	commands := make(map[string]ftpserver.Command)
	for name, command := range ftpserver.DefaultCommands() {
		commands[name] = command
	}
	commands["MLSD"] = symlinkMLSD{}
	return startFTPServerWith(t, commands)
}

func TestFTPPathsCannotEscapeMountRoot(t *testing.T) {
	ft := startSymlinkFTPServer(t)
	mountRoot := filepath.Join(ft.rootDir, "mountroot")
	if err := os.MkdirAll(filepath.Join(mountRoot, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(ft.rootDir, "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideDir := filepath.Join(ft.rootDir, "outside-dir")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(mountRoot, "inside.txt")
	if err := os.WriteFile(inside, []byte("inside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside.txt", filepath.Join(mountRoot, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside-dir", filepath.Join(mountRoot, "sub", "dirlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("inside.txt", filepath.Join(mountRoot, "insidelink")); err != nil {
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
	if r, err := d.OpenFile(context.Background(), "/link"); err == nil {
		data, _ := readAndClose(r)
		if string(data) == "secret" {
			t.Errorf("OpenFile(/link) read outside the mount root: %q", data)
		}
	}
	if r, err := d.OpenFile(context.Background(), "/sub/dirlink/keep.txt"); err == nil {
		data, _ := readAndClose(r)
		if string(data) == "keep" {
			t.Errorf("OpenFile(/sub/dirlink/keep.txt) read outside the mount root: %q", data)
		}
	}
	r, err := d.OpenFile(context.Background(), "/insidelink")
	if err != nil {
		t.Errorf("OpenFile(/insidelink) through a contained symlink: %v", err)
	} else {
		data, _ := readAndClose(r)
		if string(data) != "inside" {
			t.Errorf("OpenFile(/insidelink) = %q, want inside", data)
		}
	}
	if err := d.Remove(context.Background(), "/link"); err != nil {
		t.Fatalf("Remove(/link): %v", err)
	}
	if _, err := os.Lstat(filepath.Join(mountRoot, "link")); !os.IsNotExist(err) {
		t.Errorf("Remove(/link) left the symlink: %v", err)
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "secret" {
		t.Fatalf("outside file was changed or removed: %q, %v", got, err)
	}
	if err := d.Remove(context.Background(), "/sub"); err != nil {
		t.Fatalf("Remove(/sub): %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(outsideDir, "keep.txt")); err != nil || string(got) != "keep" {
		t.Errorf("recursive Remove followed a symlink outside the mount root: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(mountRoot, "inside.txt")); err != nil {
		t.Errorf("Remove(/sub) removed an inside file: %v", err)
	}
}

func readAndClose(r io.ReadCloser) ([]byte, error) {
	defer r.Close()
	return io.ReadAll(r)
}
