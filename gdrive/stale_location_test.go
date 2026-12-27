package gdrive

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// locationItem is one file in locationDrive. A trashed, moved or renamed item
// still answers for its ID, as Drive does; only the metadata says it no longer
// fits the path it was cached under.
type locationItem struct {
	name    string
	parent  string
	trashed bool
	content string
}

// locationDrive is a shared Drive whose metadata carries the fields that say
// where an item is now: name, parents and trashed.
type locationDrive struct {
	*fakeDrive
	items map[string]*locationItem
}

func newLocationDrive(t *testing.T) *locationDrive {
	t.Helper()
	s := &locationDrive{
		fakeDrive: newFakeDrive(t),
		items: map[string]*locationItem{
			"old-a":   {name: "a.txt", parent: "root", content: "content of old-a"},
			"old-dir": {name: "dir", parent: "root", content: ""},
			"old-b":   {name: "b.txt", parent: "old-dir", content: "content of old-b"},
			"other":   {name: "other", parent: "root", content: ""},
		},
	}
	s.handle("GET /drive/v3/files", s.list)
	s.handle("POST /drive/v3/files", s.create)
	s.handle("POST /upload/drive/v3/files", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":"created"}`)
	})
	for _, id := range []string{"old-a", "new-a", "old-dir", "new-dir", "old-b", "new-b", "other"} {
		id := id
		s.handle("GET /drive/v3/files/"+id, func(w http.ResponseWriter, r *http.Request) {
			item, ok := s.items[id]
			if !ok {
				gone(w)
				return
			}
			if r.URL.Query().Get("alt") == "media" {
				_, _ = io.WriteString(w, item.content)
				return
			}
			parents := []string{}
			if item.parent != "" {
				parents = append(parents, item.parent)
			}
			_, _ = fmt.Fprintf(w,
				`{"name":%q,"mimeType":"text/plain","size":"%d","trashed":%t,"parents":%s,"modifiedTime":"2026-01-02T03:04:05Z"}`,
				item.name, len(item.content), item.trashed, mustJSON(parents))
		})
		s.handle("DELETE /drive/v3/files/"+id, func(w http.ResponseWriter, _ *http.Request) {
			if _, ok := s.items[id]; !ok {
				gone(w)
				return
			}
			delete(s.items, id)
			w.WriteHeader(http.StatusNoContent)
		})
		s.handle("PATCH /upload/drive/v3/files/"+id, func(w http.ResponseWriter, _ *http.Request) {
			if _, ok := s.items[id]; !ok {
				gone(w)
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":%q}`, id)
		})
		s.handle("PATCH /drive/v3/files/"+id, func(w http.ResponseWriter, r *http.Request) {
			item, ok := s.items[id]
			if !ok {
				gone(w)
				return
			}
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Name != "" {
				item.name = body.Name
			}
			_, _ = fmt.Fprintf(w, `{"id":%q}`, id)
		})
	}
	return s
}

func mustJSON(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (s *locationDrive) lookup(parent, name string) string {
	if parent != "root" {
		if item, ok := s.items[parent]; !ok || item.trashed {
			return ""
		}
	}
	for id, item := range s.items {
		if item.trashed || item.parent != parent {
			continue
		}
		if name == "" || item.name == name {
			return id
		}
	}
	return ""
}

func (s *locationDrive) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	parent := ""
	if i := strings.Index(q, "'"); i >= 0 {
		rest := q[i+1:]
		if j := strings.Index(rest, "'"); j >= 0 {
			parent = rest[:j]
		}
	}
	if parent != "root" {
		item, ok := s.items[parent]
		if !ok || item.trashed {
			gone(w)
			return
		}
	}
	name := ""
	if i := strings.Index(q, "name = '"); i >= 0 {
		rest := q[i+len("name = '"):]
		if j := strings.Index(rest, "'"); j >= 0 {
			name = rest[:j]
		}
	}
	var files []string
	for id, item := range s.items {
		if item.trashed || item.parent != parent {
			continue
		}
		if name != "" && item.name != name {
			continue
		}
		files = append(files, fmt.Sprintf(`{"id":%q}`, id))
	}
	_, _ = io.WriteString(w, `{"files":[`+strings.Join(files, ",")+`]}`)
}

func (s *locationDrive) create(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name    string   `json:"name"`
		Parents []string `json:"parents"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	parent := "root"
	if len(body.Parents) > 0 {
		parent = body.Parents[0]
	}
	id := "created"
	if body.Name != "" {
		id = "created-" + body.Name
	}
	s.items[id] = &locationItem{name: body.Name, parent: parent}
	_, _ = fmt.Fprintf(w, `{"id":%q}`, id)
}

// mountLocated mounts the drive and caches the given paths.
func mountLocated(t *testing.T, s *locationDrive, paths ...string) *GDriveDriver {
	t.Helper()
	d := mountFake(t, s.fakeDrive)
	for _, path := range paths {
		if _, err := d.Stat(t.Context(), path); err != nil {
			t.Fatalf("Stat %s before the change: %v", path, err)
		}
	}
	return d
}

// Another client trashed, moved or renamed a file behind its cached ID and
// created a new file at the old path. Reads and an upload use the new file.
func TestCachedFileLocationChange(t *testing.T) {
	changes := map[string]func(*locationDrive){
		"trashed": func(s *locationDrive) {
			s.items["old-a"].trashed = true
		},
		"moved": func(s *locationDrive) {
			s.items["old-a"].parent = "other"
		},
		"renamed": func(s *locationDrive) {
			s.items["old-a"].name = "a-old.txt"
		},
	}
	uses := map[string]func(*testing.T, *locationDrive, *GDriveDriver) error{
		"Stat": func(t *testing.T, s *locationDrive, d *GDriveDriver) error {
			info, err := d.Stat(t.Context(), "/a.txt")
			if err == nil && info.Size != int64(len(s.items["new-a"].content)) {
				t.Errorf("Stat size = %d, want the new file's %d", info.Size, len(s.items["new-a"].content))
			}
			return err
		},
		"OpenFile": func(t *testing.T, s *locationDrive, d *GDriveDriver) error {
			r, err := d.OpenFile(t.Context(), "/a.txt")
			if err != nil {
				return err
			}
			defer func() { _ = r.Close() }()
			content, err := io.ReadAll(r)
			if err == nil && string(content) != s.items["new-a"].content {
				t.Errorf("OpenFile read %q, want %q", content, s.items["new-a"].content)
			}
			return err
		},
		"upload": func(t *testing.T, s *locationDrive, d *GDriveDriver) error {
			w, err := d.CreateFile(t.Context(), "/a.txt")
			if err != nil {
				return err
			}
			if _, err := io.WriteString(w, "replacement"); err != nil {
				return err
			}
			if err := w.Close(); err != nil {
				return err
			}
			got := 0
			for _, c := range s.calls {
				if c.Method == "PATCH" && c.Path == "/upload/drive/v3/files/new-a" {
					got++
				}
				if c.Method == "PATCH" && c.Path == "/upload/drive/v3/files/old-a" {
					t.Errorf("upload wrote to the stale ID old-a")
				}
			}
			if got != 1 {
				t.Errorf("upload PATCHed new-a %d times, want once", got)
			}
			return nil
		},
	}
	for changeName, change := range changes {
		for useName, use := range uses {
			t.Run(changeName+"/"+useName, func(t *testing.T) {
				s := newLocationDrive(t)
				d := mountLocated(t, s, "/a.txt")
				change(s)
				s.items["new-a"] = &locationItem{name: "a.txt", parent: "root", content: "the new replacement"}
				if err := use(t, s, d); err != nil {
					t.Fatalf("%s after the file was %s: %v", useName, changeName, err)
				}
			})
		}
	}
}

// Renaming or removing a cached folder drops every cached path below it. The
// old paths are missing until something new is created there.
func TestFolderChangeDropsCachedPathsBelow(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *locationDrive, *GDriveDriver) error{
		"Rename": func(t *testing.T, s *locationDrive, d *GDriveDriver) error {
			return d.Rename(t.Context(), "/dir", "/moved")
		},
		"Remove": func(t *testing.T, s *locationDrive, d *GDriveDriver) error {
			return d.Remove(t.Context(), "/dir")
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newLocationDrive(t)
			d := mountLocated(t, s, "/dir/b.txt")
			if err := change(t, s, d); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if _, err := d.Stat(t.Context(), "/dir/b.txt"); !errors.Is(err, api.ErrNotFound) {
				t.Errorf("Stat of the old path = %v, want api.ErrNotFound", err)
			}
			if r, err := d.OpenFile(t.Context(), "/dir/b.txt"); !errors.Is(err, api.ErrNotFound) {
				if r != nil {
					_ = r.Close()
				}
				t.Errorf("OpenFile of the old path = %v, want api.ErrNotFound", err)
			}
			s.items["new-dir"] = &locationItem{name: "dir", parent: "root"}
			s.items["new-b"] = &locationItem{name: "b.txt", parent: "new-dir", content: "content of new-b"}
			info, err := d.Stat(t.Context(), "/dir/b.txt")
			if err != nil {
				t.Fatalf("Stat of the new path: %v", err)
			}
			if info.Size != int64(len("content of new-b")) {
				t.Errorf("Stat size = %d, want the new file's size", info.Size)
			}
			r, err := d.OpenFile(t.Context(), "/dir/b.txt")
			if err != nil {
				t.Fatalf("OpenFile of the new path: %v", err)
			}
			defer func() { _ = r.Close() }()
			content, err := io.ReadAll(r)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if string(content) != "content of new-b" {
				t.Errorf("OpenFile read %q, want the new file", content)
			}
		})
	}
}
