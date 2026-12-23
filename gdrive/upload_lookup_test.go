package gdrive

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// Drive allows several files of one name in a folder, so an upload that takes
// a failed lookup for "no such file" adds a second file beside the first.
// Only a lookup that finds nothing may create one: TestCreateFileUploadsNewFile
// holds that half, and TestCreateFileUpdatesExistingFile the replacement.
func TestUploadStopsWhenTheLookupFails(t *testing.T) {
	for name, lookup := range map[string]struct {
		status int
		body   string
		want   string // names the lookup's own failure in the returned error
	}{
		"rate limit":           {http.StatusForbidden, driveError(403, "userRateLimitExceeded"), "userRateLimitExceeded"},
		"permission":           {http.StatusForbidden, driveError(403, "insufficientFilePermissions"), "insufficientFilePermissions"},
		"too many requests":    {http.StatusTooManyRequests, driveError(429, "rateLimitExceeded"), "rateLimitExceeded"},
		"server error":         {http.StatusInternalServerError, driveError(500, "backendError"), "backendError"},
		"a file without an ID": {http.StatusOK, `{"files":[{}]}`, "no id for"},
	} {
		// The parent of the second path is cached by the time the lookup of
		// the file fails.
		for _, path := range []string{"/a.txt", "/dir/a.txt"} {
			t.Run(name+path, func(t *testing.T) {
				f := newFakeDrive(t)
				f.handle("GET /drive/v3/files", func(w http.ResponseWriter, r *http.Request) {
					if strings.Contains(r.URL.Query().Get("q"), "name = 'dir'") {
						_, _ = io.WriteString(w, `{"files":[{"id":"id-dir"}]}`)
						return
					}
					w.WriteHeader(lookup.status)
					_, _ = io.WriteString(w, lookup.body)
				})
				f.json("POST /upload/drive/v3/files", http.StatusOK, `{"id":"duplicate"}`)
				d := mountFake(t, f)

				w, err := d.CreateFile(t.Context(), path)
				if err != nil {
					t.Fatalf("CreateFile: %v", err)
				}
				if _, err := io.WriteString(w, "content"); err != nil {
					t.Fatalf("write: %v", err)
				}
				err = w.Close()
				if err == nil {
					t.Error("the upload reported success though the lookup failed")
				} else if !strings.Contains(err.Error(), lookup.want) {
					t.Errorf("error %v is not the lookup's failure, want %q in it", err, lookup.want)
				}
				for _, c := range f.calls {
					if strings.HasPrefix(c.Path, "/upload/") {
						t.Errorf("%s %s was sent though the lookup failed", c.Method, c.Path)
					}
				}
			})
		}
	}
}
