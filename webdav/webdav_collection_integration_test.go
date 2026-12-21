//go:build webdav_integration

// A directory named without its trailing slash, against Apache httpd's mod_dav
// with mod_dir's DirectorySlash at its default (#83): every request for
// "/dir" is answered with a 301 to "/dir/". sabre/dav answers "/dir" itself,
// so against it this is the same sequence without the redirect.

package webdav

import (
	"context"
	"testing"
)

func TestIntegrationDirectoryWithoutTrailingSlash(t *testing.T) {
	eachServer(t, func(t *testing.T, server integrationServer) {
		a, b, dir := integrationClients(t, server)
		from, to, renamed := dir+"/from", dir+"/to", dir+"/renamed"

		if err := a.Mkdir(context.Background(), from); err != nil {
			t.Fatalf("mkdir %s: %v", from, err)
		}
		if err := a.Mkdir(context.Background(), from); err != nil {
			t.Fatalf("mkdir of the existing %s: %v", from, err)
		}
		save(t, a, from+"/inside.txt", []byte("inside"))

		info, err := b.Stat(context.Background(), from)
		if err != nil {
			t.Fatalf("stat %s: %v", from, err)
		}
		if !info.IsDir {
			t.Fatalf("stat %s reported a file", from)
		}

		if err := a.Rename(context.Background(), from, to); err != nil {
			t.Fatalf("rename %s to %s: %v", from, to, err)
		}
		absent(t, b, from)
		if got := contents(t, b, to+"/inside.txt"); string(got) != "inside" {
			t.Fatalf("the rename carried %q", got)
		}

		// A conditional rename needs the directory's revision, and only a
		// server that gives a directory one can take it.
		if server.collectionRevisions {
			observed := observe(t, a, to)
			if err := a.RenameIfMatch(to, renamed, observed.Revision, ""); err != nil {
				t.Fatalf("conditional rename %s to %s: %v", to, renamed, err)
			}
		} else {
			if info := stat(t, a, to); info.Revision != "" {
				t.Fatalf("%s reported revision %q for a directory; integrationServers says it reports none", server.name, info.Revision)
			}
			if err := a.Rename(context.Background(), to, renamed); err != nil {
				t.Fatalf("rename %s to %s: %v", to, renamed, err)
			}
		}
		absent(t, b, to)

		if err := a.Remove(context.Background(), renamed); err != nil {
			t.Fatalf("remove %s: %v", renamed, err)
		}
		absent(t, b, renamed)
	})
}
