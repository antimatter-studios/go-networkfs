package gdrive

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// sharedDrive is a drive that another client changes behind the mount. Like
// Drive, it answers 404 for an ID that is gone, both when the ID is asked for
// and when a lookup names it as the parent.
type sharedDrive struct {
	*fakeDrive
	// children is folder ID -> name -> ID. An ID that no folder holds is gone.
	children map[string]map[string]string
}

func newSharedDrive(t *testing.T) *sharedDrive {
	t.Helper()
	s := &sharedDrive{fakeDrive: newFakeDrive(t), children: map[string]map[string]string{
		"root":    {"a.txt": "old-a", "dir": "old-dir"},
		"old-dir": {"b.txt": "old-b"},
	}}
	s.handle("GET /drive/v3/files", s.list)
	s.handle("POST /drive/v3/files", s.create)
	s.handle("POST /upload/drive/v3/files", s.create)
	for _, id := range []string{"old-a", "new-a", "old-dir", "new-dir", "old-b", "new-b"} {
		s.handle("GET /drive/v3/files/"+id, s.ifPresent(id, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("alt") == "media" {
				_, _ = io.WriteString(w, "content of "+id)
				return
			}
			_, _ = fmt.Fprintf(w, `{"name":%q,"mimeType":"text/plain","size":"%d","thumbnailLink":"%s/thumbnail/%s=s220"}`,
				id, len("content of "+id), s.server.URL, id)
		}))
		s.handle("GET /thumbnail/"+id+"=s64", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "thumbnail of "+id)
		})
		done := s.ifPresent(id, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"id":%q}`, id)
		})
		s.handle("DELETE /drive/v3/files/"+id, done)
		s.handle("PATCH /upload/drive/v3/files/"+id, done)
		s.handle("PATCH /drive/v3/files/"+id, func(w http.ResponseWriter, r *http.Request) {
			for _, parent := range []string{r.URL.Query().Get("addParents"), r.URL.Query().Get("removeParents")} {
				if parent != "" && !s.present(parent) {
					gone(w)
					return
				}
			}
			done(w, r)
		})
	}
	return s
}

func gone(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, driveError(404, "notFound"))
}

func (s *sharedDrive) present(id string) bool {
	if id == "root" {
		return true
	}
	for parent, names := range s.children {
		for _, child := range names {
			if child == id {
				return s.present(parent)
			}
		}
	}
	return false
}

func (s *sharedDrive) ifPresent(id string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.present(id) {
			gone(w)
			return
		}
		h(w, r)
	}
}

func (s *sharedDrive) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	parent := strings.Split(q, "'")[1]
	if !s.present(parent) {
		gone(w)
		return
	}
	var files []string
	for name, id := range s.children[parent] {
		if !strings.Contains(q, "name = ") || strings.Contains(q, "name = '"+name+"'") {
			files = append(files, fmt.Sprintf(`{"id":%q,"name":%q}`, id, name))
		}
	}
	_, _ = io.WriteString(w, `{"files":[`+strings.Join(files, ",")+`]}`)
}

func (s *sharedDrive) create(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	for _, folder := range []string{"old-dir", "new-dir"} {
		if strings.Contains(string(body), `"parents":["`+folder+`"]`) && !s.present(folder) {
			gone(w)
			return
		}
	}
	_, _ = io.WriteString(w, `{"id":"created"}`)
}

// replaceAll is the other client: every file and folder is deleted, and one of
// the same name is created.
func (s *sharedDrive) replaceAll() {
	s.children = map[string]map[string]string{
		"root":    {"a.txt": "new-a", "dir": "new-dir"},
		"new-dir": {"b.txt": "new-b"},
	}
}

// sent counts the requests of one kind, by method and path.
func (s *sharedDrive) sent(request string) int {
	n := 0
	for _, c := range s.calls {
		if c.Method+" "+c.Path == request {
			n++
		}
	}
	return n
}

// mountCached mounts the drive and has the mount learn every ID.
func mountCached(t *testing.T, s *sharedDrive) *GDriveDriver {
	t.Helper()
	d := mountFake(t, s.fakeDrive)
	for _, path := range []string{"/a.txt", "/dir/b.txt"} {
		if _, err := d.Stat(t.Context(), path); err != nil {
			t.Fatalf("Stat %s before the change: %v", path, err)
		}
	}
	return d
}

func upload(t *testing.T, d *GDriveDriver, path string) error {
	t.Helper()
	w, err := d.CreateFile(t.Context(), path)
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if _, err := io.WriteString(w, "content"); err != nil {
		t.Fatalf("write: %v", err)
	}
	return w.Close()
}

// Another client deletes a file and creates one of the same name. The ID the
// mount remembers is gone, but the path is not. /dir/b.txt is in a folder that
// was replaced as well, so its remembered parent is of no use either.
func TestReplacedFileIsFound(t *testing.T) {
	for path, id := range map[string]string{"/a.txt": "new-a", "/dir/b.txt": "new-b"} {
		reads := map[string]func(*GDriveDriver) (string, error){
			"Stat": func(d *GDriveDriver) (string, error) {
				info, err := d.Stat(t.Context(), path)
				return "content of " + info.Name, err
			},
			"OpenFile": func(d *GDriveDriver) (string, error) {
				r, err := d.OpenFile(t.Context(), path)
				if err != nil {
					return "", err
				}
				defer func() { _ = r.Close() }()
				content, err := io.ReadAll(r)
				return string(content), err
			},
			"ReadAt": func(d *GDriveDriver) (string, error) {
				content, err := d.ReadAt(t.Context(), path, 0, 100)
				return string(content), err
			},
			"GetThumbnail": func(d *GDriveDriver) (string, error) {
				image, err := d.GetThumbnail(t.Context(), path, 64)
				return strings.Replace(string(image), "thumbnail", "content", 1), err
			},
		}
		for name, read := range reads {
			t.Run(name+path, func(t *testing.T) {
				s := newSharedDrive(t)
				d := mountCached(t, s)
				s.replaceAll()
				got, err := read(d)
				if err != nil {
					t.Fatalf("the replaced file was not found: %v", err)
				}
				if want := "content of " + id; got != want {
					t.Errorf("got %q, want %q", got, want)
				}
			})
		}
	}
}

// The calls that change the drive act on what the path names now, and send
// the request that takes effect once.
func TestReplacedFileIsChanged(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*testing.T, *GDriveDriver) error
		want   string
	}{
		"Remove": {func(t *testing.T, d *GDriveDriver) error { return d.Remove(t.Context(), "/a.txt") },
			"DELETE /drive/v3/files/new-a"},
		"Rename": {func(t *testing.T, d *GDriveDriver) error { return d.Rename(t.Context(), "/a.txt", "/c.txt") },
			"PATCH /drive/v3/files/new-a"},
		"Rename into a folder": {func(t *testing.T, d *GDriveDriver) error { return d.Rename(t.Context(), "/a.txt", "/dir/c.txt") },
			"PATCH /drive/v3/files/new-a"},
		"upload": {func(t *testing.T, d *GDriveDriver) error { return upload(t, d, "/a.txt") },
			"PATCH /upload/drive/v3/files/new-a"},
		"upload in a folder": {func(t *testing.T, d *GDriveDriver) error { return upload(t, d, "/dir/b.txt") },
			"PATCH /upload/drive/v3/files/new-b"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSharedDrive(t)
			d := mountCached(t, s)
			s.replaceAll()
			if err := c.change(t, d); err != nil {
				t.Fatalf("the replaced file was not found: %v", err)
			}
			if n := s.sent(c.want); n != 1 {
				t.Errorf("%s was sent %d times, want once", c.want, n)
			}
		})
	}
}

// A replaced folder is found by the calls that use its ID as the parent.
func TestReplacedFolderIsFound(t *testing.T) {
	for name, use := range map[string]func(*testing.T, *GDriveDriver) error{
		"ListDir": func(t *testing.T, d *GDriveDriver) error {
			entries, err := d.ListDir(t.Context(), "/dir")
			if err == nil && (len(entries) != 1 || entries[0].Name != "b.txt") {
				t.Errorf("entries = %+v, want b.txt alone", entries)
			}
			return err
		},
		"Mkdir":           func(t *testing.T, d *GDriveDriver) error { return d.Mkdir(t.Context(), "/dir/sub") },
		"upload new file": func(t *testing.T, d *GDriveDriver) error { return upload(t, d, "/dir/new.txt") },
	} {
		t.Run(name, func(t *testing.T) {
			s := newSharedDrive(t)
			d := mountCached(t, s)
			s.replaceAll()
			if err := use(t, d); err != nil {
				t.Fatalf("the replaced folder was not found: %v", err)
			}
		})
	}
}

// A file that is gone for good is still reported missing, and its old ID is
// asked for once.
func TestDeletedFileIsStillNotFound(t *testing.T) {
	s := newSharedDrive(t)
	d := mountCached(t, s)
	s.children = map[string]map[string]string{"root": {}}
	s.calls = nil
	if _, err := d.Stat(t.Context(), "/a.txt"); !errors.Is(err, api.ErrNotFound) {
		t.Errorf("Stat = %v, want api.ErrNotFound", err)
	}
	if n := s.sent("GET /drive/v3/files/old-a"); n != 1 {
		t.Errorf("the old ID was asked for %d times, want once", n)
	}
}

// When the lookup keeps giving an ID that answers 404, one more try is all.
func TestNotFoundIsRetriedAtMostOnce(t *testing.T) {
	s := newSharedDrive(t)
	d := mountCached(t, s)
	s.handle("DELETE /drive/v3/files/old-a", func(w http.ResponseWriter, _ *http.Request) { gone(w) })
	if err := d.Remove(t.Context(), "/a.txt"); !errors.Is(err, api.ErrNotFound) {
		t.Errorf("Remove = %v, want api.ErrNotFound", err)
	}
	if n := s.sent("DELETE /drive/v3/files/old-a"); n > 2 {
		t.Errorf("DELETE was sent %d times, want at most twice", n)
	}
}

// A server error leaves open whether the change was made, so it is not sent
// again.
func TestChangeIsNotRepeatedAfterAServerError(t *testing.T) {
	for request, change := range map[string]func(*testing.T, *GDriveDriver) error{
		"DELETE /drive/v3/files/old-a":       func(t *testing.T, d *GDriveDriver) error { return d.Remove(t.Context(), "/a.txt") },
		"PATCH /drive/v3/files/old-a":        func(t *testing.T, d *GDriveDriver) error { return d.Rename(t.Context(), "/a.txt", "/c.txt") },
		"PATCH /upload/drive/v3/files/old-a": func(t *testing.T, d *GDriveDriver) error { return upload(t, d, "/a.txt") },
		"POST /drive/v3/files":               func(t *testing.T, d *GDriveDriver) error { return d.Mkdir(t.Context(), "/dir/sub") },
	} {
		t.Run(request, func(t *testing.T) {
			s := newSharedDrive(t)
			d := mountCached(t, s)
			s.json(request, http.StatusInternalServerError, driveError(500, "backendError"))
			if err := change(t, d); err == nil {
				t.Error("a server error was reported as success")
			}
			if n := s.sent(request); n != 1 {
				t.Errorf("%s was sent %d times, want once", request, n)
			}
		})
	}
}
