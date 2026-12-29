package dropbox

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/dropbox/dropbox-sdk-go-unofficial/v6/dropbox/files"
)

// lookupFields is where each route's error carries its LookupError, from
// https://www.dropbox.com/developers/documentation/http/documentation.
var lookupFields = map[string]string{
	"get_metadata":     "path",
	"list_folder":      "path",
	"download":         "path",
	"get_thumbnail_v2": "path",
	"delete_v2":        "path_lookup",
	"move_v2":          "from_lookup",
}

// mountRefusing mounts a server that answers every route with the lookup
// error tag.
func mountRefusing(t *testing.T, tag string) *DropboxDriver {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		field, ok := lookupFields[path.Base(r.URL.Path)]
		if !ok {
			t.Errorf("unexpected route %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error_summary":"`+field+`/`+tag+`/..","error":{".tag":"`+field+
			`","`+field+`":{".tag":"`+tag+`"}}}`)
	}))
	t.Cleanup(server.Close)
	return mountFake(t, &fakeDropbox{t: t, server: server})
}

// operation is one driver call on a path, and whether an error still carries
// the SDK's own type for that route.
type operation struct {
	call func(*DropboxDriver) error
	sdk  func(error) bool
}

func isType[E error](err error) bool {
	var target E
	return errors.As(err, &target)
}

func operations() map[string]operation {
	ctx := context.Background()
	return map[string]operation{
		"Stat": {func(d *DropboxDriver) error { _, err := d.Stat(ctx, "/nope"); return err },
			isType[files.GetMetadataAPIError]},
		"ListDir": {func(d *DropboxDriver) error { _, err := d.ListDir(ctx, "/nope"); return err },
			isType[files.ListFolderAPIError]},
		"OpenFile": {func(d *DropboxDriver) error { _, err := d.OpenFile(ctx, "/nope"); return err },
			isType[files.DownloadAPIError]},
		"ReadAt": {func(d *DropboxDriver) error { _, err := d.ReadAt(ctx, "/nope", 0, 1); return err },
			isType[files.GetMetadataAPIError]},
		"Remove": {func(d *DropboxDriver) error { return d.Remove(ctx, "/nope") },
			isType[files.DeleteV2APIError]},
		"Rename": {func(d *DropboxDriver) error { return d.Rename(ctx, "/nope", "/new") },
			isType[files.MoveV2APIError]},
		"Checksum": {func(d *DropboxDriver) error { _, err := d.Checksum(ctx, "/nope", ""); return err },
			isType[files.GetMetadataAPIError]},
		"GetThumbnail": {func(d *DropboxDriver) error { _, err := d.GetThumbnail(ctx, "/nope", 64); return err },
			isType[files.GetThumbnailV2APIError]},
	}
}

func TestMissingPathIsNotFound(t *testing.T) {
	d := mountRefusing(t, files.LookupErrorNotFound)
	for name, op := range operations() {
		t.Run(name, func(t *testing.T) {
			err := op.call(d)
			if !errors.Is(err, api.ErrNotFound) {
				t.Errorf("error %v (%T) does not match api.ErrNotFound", err, err)
			}
			if !op.sdk(err) {
				t.Errorf("error %v (%T) no longer carries the SDK's error", err, err)
			}
		})
	}
}

// Dropbox refuses a lookup for other reasons too, and those say that
// something is there.
func TestOtherLookupErrorsAreNotNotFound(t *testing.T) {
	for _, tag := range []string{files.LookupErrorNotFile, files.LookupErrorNotFolder, files.LookupErrorRestrictedContent} {
		d := mountRefusing(t, tag)
		for name, op := range operations() {
			t.Run(tag+"/"+name, func(t *testing.T) {
				if err := op.call(d); err == nil || errors.Is(err, api.ErrNotFound) {
					t.Errorf("error = %v, want one that is not api.ErrNotFound", err)
				}
			})
		}
	}
}
