package pathconfine

import (
	"errors"
	"testing"
)

func TestConfine(t *testing.T) {
	for _, tt := range []struct{ root, in, want string }{
		{"/", "/a/b", "/a/b"},
		{"/mount", "/a/b", "/mount/a/b"},
		{"/mount", "/a/../b", "/mount/b"},
		{"/mount/", "/", "/mount"},
		{"", "/x", "/x"},
	} {
		got, err := Confine(tt.root, tt.in)
		if err != nil || got != tt.want {
			t.Errorf("Confine(%q,%q) = %q,%v want %q", tt.root, tt.in, got, err, tt.want)
		}
	}
	for _, in := range []string{"/../outside", "/a/../../outside", "../../outside"} {
		if got, err := Confine("/mount", in); !errors.Is(err, ErrEscape) {
			t.Errorf("Confine(/mount,%q) = %q,%v want ErrEscape", in, got, err)
		}
	}
}

func TestResolveFollowsContainedSymlinksAndRefusesEscapes(t *testing.T) {
	entries := map[string]Entry{
		"/mount/inside.txt": {Dir: false},
		"/mount/link":       {Symlink: true, Target: "../outside.txt"},
		"/mount/ok":         {Symlink: true, Target: "inside.txt"},
		"/mount/dir":        {Dir: true},
		"/mount/dir/up":     {Symlink: true, Target: "../../outside"},
	}
	look := func(p string) (Entry, error) { return entries[p], nil }
	for _, in := range []string{"/link", "/dir/up/secret"} {
		if got, err := Resolve("/mount", in, true, look); !errors.Is(err, ErrEscape) {
			t.Errorf("Resolve(%q) = %q,%v want ErrEscape", in, got, err)
		}
	}
	got, err := Resolve("/mount", "/ok", true, look)
	if err != nil || got != "/mount/inside.txt" {
		t.Errorf("Resolve(/ok) = %q,%v want /mount/inside.txt", got, err)
	}
	got, err = Resolve("/mount", "/link", false, look)
	if err != nil || got != "/mount/link" {
		t.Errorf("Resolve(/link, followFinal=false) = %q,%v want /mount/link", got, err)
	}
	entries["/mount/unproven"] = Entry{Symlink: true}
	if got, err := Resolve("/mount", "/unproven", true, look); !errors.Is(err, ErrEscape) {
		t.Errorf("Resolve(/unproven) = %q,%v want ErrEscape", got, err)
	}
}
