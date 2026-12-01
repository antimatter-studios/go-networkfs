//go:build webdav_integration

// The streamed listing against real servers: it describes a directory exactly
// as ListDir does, through each server's own hrefs, redirects and property
// sets.

package webdav

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestIntegrationStreamedListingMatchesListDir(t *testing.T) {
	eachServer(t, func(t *testing.T, server integrationServer) {
		a, _, dir := integrationClients(t, server)
		if err := a.Mkdir(1, dir+"/sub dir"); err != nil {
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
			want, err := a.ListDir(1, path)
			if err != nil {
				t.Fatalf("ListDir %s: %v", path, err)
			}
			got, err := api.CollectDir(func(yield func(api.FileInfo) error) error {
				return a.ListDirFunc(context.Background(), 1, path, yield)
			})
			if err != nil || !slices.Equal(byPath(got), byPath(want)) {
				t.Errorf("%s: streamed %+v, %v\nListDir %+v", path, got, err, want)
			}
		}
		if err := a.ListDirFunc(context.Background(), 1, dir+"/missing", func(api.FileInfo) error { return nil }); err == nil {
			t.Error("a missing directory listed")
		}
		if err := a.Remove(1, dir); err != nil {
			t.Fatalf("remove: %v", err)
		}
	})
}
