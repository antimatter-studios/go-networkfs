package ftp

import (
	"errors"
	"os"
	"testing"
)

type namedEntry struct {
	os.FileInfo
	name string
}

func (e namedEntry) Name() string { return e.name }

// What a listing proves about a path, on servers that answer in the ways
// real ones do.
func TestLookUp(t *testing.T) {
	refused := statusError{code: 550, msg: "550 Failed to open directory."}
	listings := map[string][]string{
		"/":        {"dir", "empty", "locked"},
		"/dir":     {"File.txt"},
		"/empty":   {},
		"/no/such": {}, // vsftpd lists a missing directory as empty
	}
	readDir := func(dir string) ([]os.FileInfo, error) {
		names, ok := listings[dir]
		if dir == "/broken" {
			return nil, errors.New("connection reset by peer")
		}
		if !ok {
			return nil, refused
		}
		var entries []os.FileInfo
		for _, name := range names {
			entries = append(entries, namedEntry{name: name})
		}
		return entries, nil
	}
	for path, want := range map[string]presence{
		"/":              present,
		"//dir/File.txt": present,
		"/dir/file.TXT":  present,
		"/dir/nope":      absent,
		"/nope":          absent,
		"/no/such/file":  absent,
		"/dir/.hidden":   unknown,
		"/empty/file":    unknown,
		"/locked/file":   unknown,
		"/broken/file":   unknown,
	} {
		if got := lookUp(readDir, path); got != want {
			t.Errorf("lookUp(%q) = %d, want %d", path, got, want)
		}
	}
}

func TestSaysMissing(t *testing.T) {
	for text, want := range map[string]bool{
		"/a/does not exist: No such file or directory": true,
		"File not found": true,
		"The system cannot find the file specified.": true,
		"/a/does not exist: Permission denied":       false,
		"/a/does not exist: Not a directory":         false,
		"File does not exist or access denied":       false,
		"Failed to open file.":                       false,
		"Delete operation failed.":                   false,
	} {
		if got := saysMissing(statusError{code: 550, msg: text}, "/a/does not exist"); got != want {
			t.Errorf("saysMissing(%q) = %v, want %v", text, got, want)
		}
	}
}
