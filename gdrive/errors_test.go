package gdrive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// providerError is how a caller reads Drive's own status and reason.
type providerError interface {
	error
	HTTPStatus() int
	Reason() string
}

// driveError is an error body as Drive documents it.
func driveError(status int, reason string) string {
	return fmt.Sprintf(`{"error":{"code":%d,"message":"refused by the test","errors":[{"domain":"global","reason":%q,"message":"refused by the test"}]}}`,
		status, reason)
}

// operations is every call that can reach Drive for a path. Rename crosses
// folders, so that it looks up both parents.
var operations = map[string]func(*GDriveDriver) error{
	"Stat": func(d *GDriveDriver) error {
		_, err := d.Stat(context.Background(), "/a.txt")
		return err
	},
	"ListDir": func(d *GDriveDriver) error {
		_, err := d.ListDir(context.Background(), "/dir")
		return err
	},
	"OpenFile": func(d *GDriveDriver) error {
		r, err := d.OpenFile(context.Background(), "/a.txt")
		if err == nil {
			_ = r.Close()
		}
		return err
	},
	"ReadAt": func(d *GDriveDriver) error {
		_, err := d.ReadAt(context.Background(), "/a.txt", 0, 4)
		return err
	},
	"GetThumbnail": func(d *GDriveDriver) error {
		_, err := d.GetThumbnail(context.Background(), "/a.txt", 64)
		return err
	},
	"CreateFile": func(d *GDriveDriver) error {
		w, err := d.CreateFile(context.Background(), "/dir/a.txt")
		if err != nil {
			return err
		}
		if _, err := io.WriteString(w, "content"); err != nil {
			return err
		}
		return w.Close()
	},
	"Mkdir":  func(d *GDriveDriver) error { return d.Mkdir(context.Background(), "/dir/new") },
	"Remove": func(d *GDriveDriver) error { return d.Remove(context.Background(), "/a.txt") },
	"Rename": func(d *GDriveDriver) error { return d.Rename(context.Background(), "/a.txt", "/dir/b.txt") },
}

func requireProviderError(t *testing.T, err error, status int, reason string) {
	t.Helper()
	var provider providerError
	if !errors.As(err, &provider) {
		t.Fatalf("error %v (%T) does not hold Drive's status and reason", err, err)
	}
	if provider.HTTPStatus() != status || provider.Reason() != reason {
		t.Errorf("Drive's error = %d %q, want %d %q", provider.HTTPStatus(), provider.Reason(), status, reason)
	}
}

// failingRequests is each place an operation can be refused: looking the path
// up, and the request that follows once the path has an ID.
func failingRequests(t *testing.T, status int, body string, check func(t *testing.T, err error)) {
	t.Helper()
	for name, operation := range operations {
		t.Run(name+"/lookup", func(t *testing.T) {
			f := newFakeDrive(t)
			f.json("GET /drive/v3/files", status, body)
			check(t, operation(mountFake(t, f)))
		})
		t.Run(name+"/request", func(t *testing.T) {
			f := newFakeDrive(t)
			f.handle("GET /drive/v3/files", func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query().Get("q")
				// Mkdir and Rename first check that the name they write is
				// absent; every other lookup names an existing item.
				if strings.Contains(q, "name = 'new'") || strings.Contains(q, "name = 'b.txt'") {
					_, _ = io.WriteString(w, `{"files":[]}`)
					return
				}
				if strings.Contains(q, "name = ") {
					_, _ = io.WriteString(w, `{"files":[{"id":"id-a"}]}`)
					return
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			})
			for _, request := range []string{
				"GET /drive/v3/files/id-a", "DELETE /drive/v3/files/id-a", "PATCH /drive/v3/files/id-a",
				"POST /drive/v3/files", "PATCH /upload/drive/v3/files/id-a",
			} {
				f.json(request, status, body)
			}
			check(t, operation(mountFake(t, f)))
		})
	}
}

func TestRefusedRequestIsPermissionDenied(t *testing.T) {
	const reason = "insufficientFilePermissions"
	failingRequests(t, http.StatusForbidden, driveError(403, reason), func(t *testing.T, err error) {
		if !errors.Is(err, api.ErrPermissionDenied) {
			t.Errorf("error %v (%T) does not match api.ErrPermissionDenied", err, err)
		}
		requireProviderError(t, err, 403, reason)
	})
}

// Drive answers 404 for an ID that is gone, or that the user may not see.
func TestMissingFileIDIsNotFound(t *testing.T) {
	const reason = "notFound"
	failingRequests(t, http.StatusNotFound, driveError(404, reason), func(t *testing.T, err error) {
		if !errors.Is(err, api.ErrNotFound) {
			t.Errorf("error %v (%T) does not match api.ErrNotFound", err, err)
		}
		requireProviderError(t, err, 404, reason)
	})
}

// A path that no lookup finds is a missing file without any error of Drive's.
func TestMissingPathIsNotFound(t *testing.T) {
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			f := newFakeDrive(t)
			f.json("GET /drive/v3/files", http.StatusOK, `{"files":[]}`)
			err := operation(mountFake(t, f))
			if !errors.Is(err, api.ErrNotFound) {
				t.Errorf("error %v (%T) does not match api.ErrNotFound", err, err)
			}
		})
	}
}

// The content request can be refused after the metadata was served.
func TestRefusedDownloadIsPermissionDenied(t *testing.T) {
	for _, name := range []string{"OpenFile", "ReadAt"} {
		t.Run(name, func(t *testing.T) {
			f := newFakeDrive(t)
			f.json("GET /drive/v3/files", http.StatusOK, `{"files":[{"id":"id-a"}]}`)
			f.handle("GET /drive/v3/files/id-a", func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("alt") == "media" {
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, driveError(403, "appNotAuthorizedToFile"))
					return
				}
				_, _ = io.WriteString(w, `{"mimeType":"text/plain","size":"7"}`)
			})
			err := operations[name](mountFake(t, f))
			if !errors.Is(err, api.ErrPermissionDenied) {
				t.Errorf("error %v (%T) does not match api.ErrPermissionDenied", err, err)
			}
			requireProviderError(t, err, 403, "appNotAuthorizedToFile")
		})
	}
}

// Drive also answers 403 when a limit is reached, or when no permission would
// make the request work. Those are not refusals of permission: waiting, or
// freeing space, is what helps. Only the reason tells them apart.
// https://developers.google.com/workspace/drive/api/guides/handle-errors
func TestForbiddenByALimitIsNotPermissionDenied(t *testing.T) {
	for _, reason := range []string{
		"rateLimitExceeded", "userRateLimitExceeded", "dailyLimitExceeded", "sharingRateLimitExceeded",
		"storageQuotaExceeded", "activeItemCreationLimitExceeded", "numChildrenInNonRootLimitExceeded",
		"teamDriveFileLimitExceeded", "teamDriveHierarchyTooDeep", "myDriveHierarchyDepthLimitExceeded",
		"exportSizeLimitExceeded", "downloadQuotaExceeded", "fileNotDownloadable", "fileNotExportable",
		"teamDrivesFolderMoveInNotSupported", "teamDrivesParentLimit",
	} {
		t.Run(reason, func(t *testing.T) {
			f := newFakeDrive(t)
			f.json("GET /drive/v3/files", http.StatusForbidden, driveError(403, reason))
			err := operations["ListDir"](mountFake(t, f))
			if err == nil {
				t.Fatal("a 403 was reported as success")
			}
			if errors.Is(err, api.ErrPermissionDenied) {
				t.Errorf("error %v matches api.ErrPermissionDenied", err)
			}
			requireProviderError(t, err, 403, reason)
		})
	}
}

// Without a reason to say otherwise, a 403 is a refusal.
func TestForbiddenWithoutAReasonIsPermissionDenied(t *testing.T) {
	for name, body := range map[string]string{
		"no body": "", "not JSON": "<html>Forbidden</html>", "no reason": `{"error":{"code":403,"message":"Forbidden"}}`,
		"unknown reason": driveError(403, "somethingNew"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeDrive(t)
			f.json("GET /drive/v3/files", http.StatusForbidden, body)
			err := operations["ListDir"](mountFake(t, f))
			if !errors.Is(err, api.ErrPermissionDenied) {
				t.Errorf("error %v (%T) does not match api.ErrPermissionDenied", err, err)
			}
		})
	}
}

func TestOtherStatusesMatchNoSentinel(t *testing.T) {
	f := newFakeDrive(t)
	f.json("GET /drive/v3/files", http.StatusTooManyRequests, driveError(429, "rateLimitExceeded"))
	err := operations["ListDir"](mountFake(t, f))
	if errors.Is(err, api.ErrPermissionDenied) || errors.Is(err, api.ErrNotFound) {
		t.Errorf("error %v matches a sentinel", err)
	}
	requireProviderError(t, err, 429, "rateLimitExceeded")
}
