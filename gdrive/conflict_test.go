package gdrive

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// Drive allows several items of one name in a folder, so a create or rename
// that does not look for the name first silently leaves a duplicate behind.

func (f *fakeDrive) postCount() int {
	n := 0
	for _, c := range f.calls {
		if c.Method == "POST" && c.Path == "/drive/v3/files" {
			n++
		}
	}
	return n
}

func (f *fakeDrive) patchCount() int {
	n := 0
	for _, c := range f.calls {
		if c.Method == "PATCH" && strings.HasPrefix(c.Path, "/drive/v3/files/") {
			n++
		}
	}
	return n
}

func TestMkdirOfAnExistingNameFailsWithoutCreating(t *testing.T) {
	f := newFakeDrive(t)
	f.handle("GET /drive/v3/files", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("q"), "name = 'dir'") {
			_, _ = w.Write([]byte(filesResponse([3]string{"id-dir", "dir", folderMime})))
			return
		}
		_, _ = w.Write([]byte(`{"files":[]}`))
	})
	f.json("POST /drive/v3/files", http.StatusOK, `{"id":"duplicate"}`)
	d := mountFake(t, f)

	err := d.Mkdir(t.Context(), "/dir")
	if !errors.Is(err, api.ErrExists) {
		t.Errorf("Mkdir of an existing folder: error %v (%T), want api.ErrExists", err, err)
	}
	if n := f.postCount(); n != 0 {
		t.Errorf("Mkdir of an existing folder sent %d create request(s), want none", n)
	}
}

func TestMkdirPropagatesAFailedLookup(t *testing.T) {
	f := newFakeDrive(t)
	f.json("GET /drive/v3/files", http.StatusForbidden, driveError(403, "insufficientFilePermissions"))
	f.json("POST /drive/v3/files", http.StatusOK, `{"id":"created"}`)
	d := mountFake(t, f)

	err := d.Mkdir(t.Context(), "/dir")
	if !errors.Is(err, api.ErrPermissionDenied) {
		t.Errorf("Mkdir after a refused lookup: error %v (%T), want api.ErrPermissionDenied", err, err)
	}
	if n := f.postCount(); n != 0 {
		t.Errorf("Mkdir after a refused lookup sent %d create request(s), want none", n)
	}
}

func TestRenameOntoAnExistingNameFailsWithoutRenaming(t *testing.T) {
	f := newFakeDrive(t)
	f.handle("GET /drive/v3/files", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		switch {
		case strings.Contains(q, "name = 'a.txt'"):
			_, _ = w.Write([]byte(`{"files":[{"id":"id-a"}]}`))
		case strings.Contains(q, "name = 'b.txt'"):
			_, _ = w.Write([]byte(`{"files":[{"id":"id-b"}]}`))
		default:
			_, _ = w.Write([]byte(`{"files":[]}`))
		}
	})
	f.json("PATCH /drive/v3/files/id-a", http.StatusOK, `{"id":"id-a"}`)
	d := mountFake(t, f)

	err := d.Rename(t.Context(), "/a.txt", "/b.txt")
	if !errors.Is(err, api.ErrExists) {
		t.Errorf("Rename onto an existing name: error %v (%T), want api.ErrExists", err, err)
	}
	if n := f.patchCount(); n != 0 {
		t.Errorf("Rename onto an existing name sent %d update request(s), want none", n)
	}
}

func TestRenamePropagatesAFailedDestinationLookup(t *testing.T) {
	f := newFakeDrive(t)
	f.handle("GET /drive/v3/files", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		if strings.Contains(q, "name = 'a.txt'") {
			_, _ = w.Write([]byte(`{"files":[{"id":"id-a"}]}`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(driveError(403, "insufficientFilePermissions")))
	})
	f.json("PATCH /drive/v3/files/id-a", http.StatusOK, `{"id":"id-a"}`)
	d := mountFake(t, f)

	err := d.Rename(t.Context(), "/a.txt", "/b.txt")
	if !errors.Is(err, api.ErrPermissionDenied) {
		t.Errorf("Rename after a refused destination lookup: error %v (%T), want api.ErrPermissionDenied", err, err)
	}
	if n := f.patchCount(); n != 0 {
		t.Errorf("Rename after a refused destination lookup sent %d update request(s), want none", n)
	}
}
