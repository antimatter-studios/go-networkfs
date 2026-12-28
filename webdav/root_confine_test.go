package webdav

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestWebDAVPathsCannotEscapePathPrefix(t *testing.T) {
	url, root := startWebDAVServer(t)
	if err := os.Mkdir(filepath.Join(root, "mountroot"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := &WebDAVDriver{}
	if err := d.Mount(context.Background(), map[string]string{"url": url, "path": "/mountroot"}); err != nil {
		t.Fatalf("mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })

	for _, p := range []string{"/../outside.txt", "/a/../../outside.txt"} {
		if r, err := d.OpenFile(context.Background(), p); err == nil {
			data, _ := io.ReadAll(r)
			_ = r.Close()
			t.Errorf("OpenFile(%q) escaped the path prefix: %q", p, data)
		}
		if _, err := d.Stat(context.Background(), p); err == nil {
			t.Errorf("Stat(%q) escaped the path prefix", p)
		}
		if err := d.Remove(context.Background(), p); err == nil {
			t.Errorf("Remove(%q) escaped the path prefix", p)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("outside file was removed: %v", err)
	}
}
