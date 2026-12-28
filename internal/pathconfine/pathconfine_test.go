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
