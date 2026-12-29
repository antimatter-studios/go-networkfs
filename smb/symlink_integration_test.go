//go:build smb_integration

package smb

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/internal/pathconfine"
	smb2 "github.com/antimatter-studios/go-smb2-hirochachacha/v2"
)

// openIntegrationShare connects to the test Samba share without going through
// the driver. The fixture needs a server-side API to create SMB2 reparse-point
// symlinks, which the driver itself does not expose as an operation.
func openIntegrationShare(t *testing.T) *smb2.Share {
	t.Helper()
	cfg := requireEnv(t)
	port := cfg["port"]
	if port == "" {
		port = "445"
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(cfg["host"], port), 5*time.Second)
	if err != nil {
		t.Fatalf("dial SMB %s:%s: %v", cfg["host"], port, err)
	}
	dialer := &smb2.Dialer{
		Initiator: &smb2.NTLMInitiator{User: cfg["user"], Password: cfg["pass"]},
	}
	session, err := dialer.DialConn(context.Background(), conn, cfg["host"])
	if err != nil {
		_ = conn.Close()
		t.Fatalf("SMB session: %v", err)
	}
	share, err := session.Mount(cfg["share"])
	if err != nil {
		_ = session.Logoff()
		_ = conn.Close()
		t.Fatalf("mount share %q: %v", cfg["share"], err)
	}
	t.Cleanup(func() {
		_ = share.Umount()
		_ = session.Logoff()
		_ = conn.Close()
	})
	return share
}

// liveSharePath joins paths under the optional SMB_ROOT sandbox the rig may
// point a hand-run at, without leading slashes.
func liveSharePath(cfg map[string]string, parts ...string) string {
	all := make([]string, 0, len(parts)+1)
	if root := strings.Trim(strings.ReplaceAll(cfg["root"], "\\", "/"), "/"); root != "" {
		all = append(all, root)
	}
	for _, p := range parts {
		if p = strings.Trim(p, "/"); p != "" {
			all = append(all, p)
		}
	}
	return strings.Join(all, "/")
}

func mountIntegrationRoot(t *testing.T, root string) *SMBDriver {
	t.Helper()
	cfg := requireEnv(t)
	cfg["root"] = root
	d := &SMBDriver{}
	if err := d.Mount(context.Background(), cfg); err != nil {
		t.Fatalf("mount root %q: %v", root, err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
	return d
}

func requireEscape(t *testing.T, op string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s succeeded, want pathconfine.ErrEscape", op)
	}
	if !errors.Is(err, pathconfine.ErrEscape) {
		t.Fatalf("%s error = %v, want pathconfine.ErrEscape", op, err)
	}
}

func TestIntegrationSymlinksCannotEscapeMountRoot(t *testing.T) {
	cfg := requireEnv(t)
	share := openIntegrationShare(t)

	baseRel := strings.Trim(uniquePath(t), "/")
	shareRoot := liveSharePath(cfg, baseRel, "root")
	outsideDir := liveSharePath(cfg, baseRel, "outside-dir")
	outsideFile := liveSharePath(cfg, baseRel, "outside.txt")
	driverRoot := "/" + shareRoot
	t.Cleanup(func() { _ = share.RemoveAll(liveSharePath(cfg, baseRel)) })

	for _, dir := range []string{
		liveSharePath(cfg, baseRel),
		shareRoot,
		shareRoot + "/tree",
		shareRoot + "/tree/sub",
		outsideDir,
	} {
		if err := share.Mkdir(dir, 0777); err != nil && !os.IsExist(err) {
			t.Fatalf("Mkdir(%q): %v", dir, err)
		}
	}
	writeShareFile := func(name, content string) {
		t.Helper()
		w, err := share.Create(name)
		if err != nil {
			t.Fatalf("Create(%q): %v", name, err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			_ = w.Close()
			t.Fatalf("write %q: %v", name, err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("close %q: %v", name, err)
		}
	}
	writeShareFile(shareRoot+"/inside.txt", "inside")
	writeShareFile(shareRoot+"/tree/sub/nested.txt", "nested")
	writeShareFile(outsideFile, "secret")
	writeShareFile(outsideDir+"/keep.txt", "keep")

	createLink := func(target, link string) {
		t.Helper()
		if err := share.Symlink(target, link); err != nil {
			t.Fatalf("create Samba reparse-point symlink %q -> %q: %v "+
				"(the live SMB symlink test needs Samba >= 4.21 and a share user "+
				"allowed to set reparse points)", link, target, err)
		}
		fi, err := share.Lstat(link)
		if err != nil {
			t.Fatalf("Lstat(%q): %v", link, err)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("Samba did not expose %q as a reparse-point symlink: mode=%v", link, fi.Mode())
		}
		got, err := share.Readlink(link)
		if err != nil {
			t.Fatalf("Readlink(%q): %v", link, err)
		}
		if got != target {
			t.Fatalf("Readlink(%q) = %q, want %q", link, got, target)
		}
	}
	createLink(`..\outside.txt`, shareRoot+"/escape-file")
	createLink(`inside.txt`, shareRoot+"/inside-link")
	createLink(`..\outside-dir`, shareRoot+"/escape-dir")
	createLink(`sub`, shareRoot+"/tree/inside-dir")
	createLink(`..\..\outside-dir`, shareRoot+"/tree/escape-dir")

	d := mountIntegrationRoot(t, driverRoot)
	ctx := context.Background()

	for _, tt := range []struct {
		op  string
		run func() error
	}{
		{"OpenFile(/escape-file)", func() error {
			r, err := d.OpenFile(ctx, "/escape-file")
			if r != nil {
				_, _ = io.ReadAll(r)
				_ = r.Close()
			}
			return err
		}},
		{"Stat(/escape-file)", func() error { _, err := d.Stat(ctx, "/escape-file"); return err }},
		{"ListDir(/escape-dir)", func() error { _, err := d.ListDir(ctx, "/escape-dir"); return err }},
		{"OpenFile(/escape-dir/keep.txt)", func() error {
			r, err := d.OpenFile(ctx, "/escape-dir/keep.txt")
			if r != nil {
				_ = r.Close()
			}
			return err
		}},
	} {
		requireEscape(t, tt.op, tt.run())
	}

	readFile := func(name string) string {
		t.Helper()
		r, err := d.OpenFile(ctx, name)
		if err != nil {
			t.Fatalf("OpenFile(%q): %v", name, err)
		}
		got, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil {
			t.Fatalf("read %q: %v", name, err)
		}
		return string(got)
	}
	if got := readFile("/inside-link"); got != "inside" {
		t.Fatalf("OpenFile(/inside-link) = %q, want %q", got, "inside")
	}
	if got := readFile("/tree/inside-dir/nested.txt"); got != "nested" {
		t.Fatalf("OpenFile(/tree/inside-dir/nested.txt) = %q, want %q", got, "nested")
	}

	if err := d.Remove(ctx, "/escape-file"); err != nil {
		t.Fatalf("Remove(/escape-file): %v", err)
	}
	if _, err := share.Lstat(shareRoot + "/escape-file"); err == nil {
		t.Fatal("Remove(/escape-file) left the link behind")
	}
	if _, err := share.Stat(outsideFile); err != nil {
		t.Fatalf("Remove(/escape-file) followed the link and removed %s: %v", outsideFile, err)
	}

	if err := d.Remove(ctx, "/tree"); err != nil {
		t.Fatalf("Remove(/tree): %v", err)
	}
	if _, err := share.Stat(outsideDir + "/keep.txt"); err != nil {
		t.Fatalf("recursive Remove followed tree/escape-dir and removed outside-dir/keep.txt: %v", err)
	}
	if _, err := d.Stat(ctx, "/tree"); err == nil {
		t.Fatal("Remove(/tree) left the directory behind")
	}
	if err := d.Remove(ctx, "/escape-dir"); err != nil {
		t.Fatalf("Remove(/escape-dir): %v", err)
	}
	if _, err := share.Stat(outsideDir + "/keep.txt"); err != nil {
		t.Fatalf("Remove(/escape-dir) followed the link and removed outside-dir/keep.txt: %v", err)
	}
}
