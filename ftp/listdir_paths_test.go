package ftp

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A listing's child paths have one separator between the directory and the
// entry's name, including when the caller lists the root as "/" or names a
// directory with a trailing slash. ListDirFunc already does this; ListDir
// joined them blindly and produced "//a.txt" and "/sub//b.txt".
func TestListDirChildPathsHaveOneSeparator(t *testing.T) {
	ft := startFTPServer(t)
	if err := os.MkdirAll(filepath.Join(ft.rootDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.txt", "sub/b.txt"} {
		if err := os.WriteFile(filepath.Join(ft.rootDir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d := mount(t, ft)
	for _, tt := range []struct {
		dir  string
		name string
		want string
	}{
		{"/", "a.txt", "/a.txt"},
		{"/sub", "b.txt", "/sub/b.txt"},
		{"/sub/", "b.txt", "/sub/b.txt"},
	} {
		entries, err := d.ListDir(context.Background(), 7, tt.dir)
		if err != nil {
			t.Fatalf("ListDir %q: %v", tt.dir, err)
		}
		found := false
		for _, e := range entries {
			if e.Name == tt.name {
				found = true
				if e.Path != tt.want {
					t.Errorf("ListDir(%q) entry %q Path = %q, want %q", tt.dir, e.Name, e.Path, tt.want)
				}
			}
		}
		if !found {
			t.Errorf("ListDir(%q) did not list %q: %+v", tt.dir, tt.name, entries)
		}
	}
}
