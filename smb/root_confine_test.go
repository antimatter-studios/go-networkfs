package smb

import (
	"path"
	"testing"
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
