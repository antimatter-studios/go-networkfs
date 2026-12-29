package smb

import (
	"errors"
	"os"
	"path"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/internal/pathconfine"
)

func TestSMBCleanPathConfinedToRoot(t *testing.T) {
	m := &smbMount{rootPath: "/mount"}
	for _, tt := range []struct{ in, want string }{
		{"/../outside.txt", "mount/outside.txt"},
		{"/a/../../outside.txt", "mount/outside.txt"},
		{`\..\outside.txt`, "mount/outside.txt"},
	} {
		got := m.cleanPath(tt.in)
		if got != tt.want {
			t.Errorf("cleanPath(%q) = %q, want %q", tt.in, got, tt.want)
		}
		if cleaned := path.Clean(got); cleaned == "outside.txt" || path.IsAbs(cleaned) || cleaned == ".." {
			t.Errorf("cleanPath(%q) escaped the mount root: %q", tt.in, got)
		}
	}
}

type fakeSMBEntry struct {
	mode   os.FileMode
	target string
}

type fakeSMBFS struct {
	entries map[string]fakeSMBEntry
}

func (f fakeSMBFS) Lstat(name string) (os.FileInfo, error) {
	e, ok := f.entries[name]
	if !ok {
		return nil, os.ErrNotExist
	}
	return fakeSMBInfo{name: path.Base(name), mode: e.mode}, nil
}

func (f fakeSMBFS) Readlink(name string) (string, error) {
	e, ok := f.entries[name]
	if !ok || e.mode&os.ModeSymlink == 0 {
		return "", errors.New("not a symlink")
	}
	if e.target == "" {
		return "", errors.New("no target")
	}
	return e.target, nil
}

type fakeSMBInfo struct {
	name string
	mode os.FileMode
}

func (i fakeSMBInfo) Name() string       { return i.name }
func (i fakeSMBInfo) Size() int64        { return 0 }
func (i fakeSMBInfo) Mode() os.FileMode  { return i.mode }
func (i fakeSMBInfo) ModTime() time.Time { return time.Time{} }
func (i fakeSMBInfo) IsDir() bool        { return i.mode.IsDir() }
func (i fakeSMBInfo) Sys() any           { return nil }

func TestSMBSymlinksCannotEscapeMountRoot(t *testing.T) {
	m := &smbMount{rootPath: "/mount"}
	fs := fakeSMBFS{entries: map[string]fakeSMBEntry{
		"mount/inside.txt": {mode: 0},
		"mount/link":       {mode: os.ModeSymlink, target: `..\outside.txt`},
		"mount/ok":         {mode: os.ModeSymlink, target: "inside.txt"},
		"mount/unproven":   {mode: os.ModeSymlink},
	}}
	for _, in := range []string{"/link", `\link`} {
		if got, err := m.resolvePath(fs, in, true); !errors.Is(err, pathconfine.ErrEscape) {
			t.Errorf("resolvePath(%q) = %q,%v want ErrEscape", in, got, err)
		}
	}
	if got, err := m.resolvePath(fs, "/ok", true); err != nil || got != "mount/inside.txt" {
		t.Errorf("resolvePath(/ok) = %q,%v want mount/inside.txt", got, err)
	}
	if got, err := m.resolvePath(fs, "/link", false); err != nil || got != "mount/link" {
		t.Errorf("resolvePath(/link, followFinal=false) = %q,%v want mount/link", got, err)
	}
	if got, err := m.resolvePath(fs, "/unproven", true); !errors.Is(err, pathconfine.ErrEscape) {
		t.Errorf("resolvePath(/unproven) = %q,%v want ErrEscape", got, err)
	}
}
