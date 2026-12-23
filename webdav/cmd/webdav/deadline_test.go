package main

import (
	"fmt"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

// A server that accepts the connection and never answers holds a mount until
// its deadline, and no longer. A mount reports every failure as 1.
func TestAMountOfASilentServerEndsAtItsDeadline(t *testing.T) {
	host, port, stop := streamtest.SilentServer(t)
	config := stringToC(fmt.Sprintf(`{"url":"http://%s:%s","deadline_ms":"100"}`, host, port))
	defer webdav_free(config)
	streamtest.Within(t, "mount", 1, stop, func() int { return int(webdav_mount(1, config)) })
}

// The deadline here is NETWORKFS_CALL_TIMEOUT_MS.
func TestCallsOnASilentServerReturn4AtTheirDeadline(t *testing.T) {
	h := streamtest.NewHung(t)
	t.Setenv("NETWORKFS_CALL_TIMEOUT_MS", "100")
	mounts.Attach(1, h)
	t.Cleanup(func() { h.Stop(); mounts.DetachAll() })
	path := stringToC("/file")
	defer webdav_free(path)
	streamtest.Deadlines(t, h, path, webdav_stat, webdav_listdir, webdav_openfile, webdav_writefile,
		webdav_mkdir, webdav_remove, webdav_rename, webdav_free)
	streamtest.Within(t, "unmount", 4, h.Stop, func() int { return int(webdav_unmount(1)) })
}

// The deadline covers the contents of a file, not only opening it.
func TestAFileWhoseServerStopsPartWayEndsAtItsDeadline(t *testing.T) {
	t.Setenv("NETWORKFS_CALL_TIMEOUT_MS", "100")
	path := stringToC("/file")
	defer webdav_free(path)
	streamtest.Contents(t, func(t *testing.T, stalled *streamtest.Stalled) {
		mounts.Attach(1, stalled)
		t.Cleanup(func() { stalled.Stop(); mounts.DetachAll() })
	}, path, webdav_openfile, webdav_writefile)
}

// mountStalling mounts the real driver on a server that stops answering.
func mountStalling(t *testing.T) func() {
	host, stop := streamtest.StallingHTTP(t)
	config := stringToC(fmt.Sprintf(`{"url":"http://%s","deadline_ms":"1000"}`, host))
	defer webdav_free(config)
	if got := webdav_mount(1, config); got != 0 {
		t.Fatalf("mount = %d, want 0", got)
	}
	t.Cleanup(func() { webdav_unmount(1) })
	return stop
}

func TestAResourceWhoseServerStopsPartWayEndsAtItsDeadline(t *testing.T) {
	path := stringToC("/file")
	defer webdav_free(path)
	streamtest.Transfers(t, mountStalling, path, webdav_writefile, webdav_openfile)
}

// A server that stops answering ends a conditional change at its deadline.
func TestConditionalChangesEndAtTheirDeadline(t *testing.T) {
	path, target, revision := stringToC("/file"), stringToC("/target"), stringToC(`"one"`)
	defer webdav_free(path)
	defer webdav_free(target)
	defer webdav_free(revision)
	empty := noBytes(bytesFromC)
	streamtest.Each(t, mountStalling, map[string]func(*testing.T) int{
		"writefile_if": func(*testing.T) int { return int(webdav_writefile_if(1, path, empty, revision)) },
		"writefile_if_revision": func(t *testing.T) int {
			created := revision
			got := int(webdav_writefile_if_revision(1, path, empty, revision, &created))
			if created != nil {
				t.Error("a write that passed its deadline reported a revision")
			}
			return got
		},
		"remove_if": func(*testing.T) int { return int(webdav_remove_if(1, path, revision)) },
		"rename_if": func(*testing.T) int { return int(webdav_rename_if(1, path, target, revision, nil)) },
	})
}

// noBytes returns the zero of a C type that a test cannot name.
func noBytes[B, R any](func(B) (R, bool)) (empty B) { return empty }
