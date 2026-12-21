//go:build webdav_integration

// The driver's listing and Stat against real servers: they describe resources
// exactly as gowebdav reads them, through each server's own hrefs, redirects
// and property sets.

package webdav

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestIntegrationListingMatchesGowebdav(t *testing.T) {
	eachServer(t, func(t *testing.T, server integrationServer) {
		a, _, dir := integrationClients(t, server)
		if err := a.Mkdir(context.Background(), 1, dir+"/sub dir"); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		save(t, a, 1, dir+"/plain.txt", []byte("plain"))
		save(t, a, 1, dir+"/ü ñ.bin", []byte("unicode"))

		byPath := func(entries []api.FileInfo) []api.FileInfo {
			slices.SortFunc(entries, func(x, y api.FileInfo) int { return strings.Compare(x.Path, y.Path) })
			return entries
		}
		// With and without the trailing slash, which Apache redirects.
		for _, path := range []string{dir, dir + "/", dir + "/sub dir"} {
			want, err := readDir(a, path)
			if err != nil {
				t.Fatalf("gowebdav %s: %v", path, err)
			}
			got, err := a.ListDir(context.Background(), 1, path)
			if err != nil || !slices.Equal(byPath(got), byPath(want)) {
				t.Errorf("%s: listed %+v, %v\ngowebdav %+v", path, got, err, want)
			}
		}
		for _, path := range []string{dir, dir + "/sub dir", dir + "/plain.txt", dir + "/ü ñ.bin"} {
			want, err := statGowebdav(a, path)
			if err != nil {
				t.Fatalf("gowebdav stat %s: %v", path, err)
			}
			// A weak tag may have turned strong between the two requests.
			got, err := a.Stat(context.Background(), 1, path)
			if got.Revision != want.Revision && api.SameRevision(got.Revision, want.Revision) {
				got.Revision = want.Revision
			}
			if err != nil || got != want {
				t.Errorf("%s: stat %+v, %v\ngowebdav %+v", path, got, err, want)
			}
		}
		if _, err := a.Stat(context.Background(), 1, dir+"/missing"); err == nil {
			t.Error("a missing file was described")
		}
		if _, err := a.ListDir(context.Background(), 1, dir+"/missing"); err == nil {
			t.Error("a missing directory listed")
		}
		if err := a.Remove(context.Background(), 1, dir); err != nil {
			t.Fatalf("remove: %v", err)
		}
	})
}
