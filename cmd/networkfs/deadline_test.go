package main

import (
	"fmt"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

func TestCallsOnASilentServerReturn4AtTheirDeadline(t *testing.T) {
	h := streamtest.NewHung(t)
	t.Setenv("NETWORKFS_CALL_TIMEOUT_MS", "100")
	manager.Attach(1, h)
	t.Cleanup(func() { h.Stop(); manager.DetachAll() })
	path := stringToC("/file")
	defer networkfs_free(path)
	streamtest.Deadlines(t, h, path, networkfs_stat, networkfs_listdir, networkfs_openfile, networkfs_writefile,
		networkfs_mkdir, networkfs_remove, networkfs_rename, networkfs_free)
	streamtest.Within(t, "get_thumbnail", 4, h.Stop, func() int {
		out, message := noByteSlice(networkfs_get_thumbnail), stringToC("")
		networkfs_free(message)
		message = nil
		defer func() { networkfs_free(message) }()
		return int(networkfs_get_thumbnail(1, path, 64, &out, &message))
	})
}

// noByteSlice returns the zero of the type get_thumbnail fills in, which a
// test cannot name.
func noByteSlice[I, E, B, R any](func(I, *E, I, *B, **E) R) (empty B) { return empty }

// The deadline covers the contents of a file, not only opening it.
func TestAFileWhoseServerStopsPartWayEndsAtItsDeadline(t *testing.T) {
	t.Setenv("NETWORKFS_CALL_TIMEOUT_MS", "100")
	path := stringToC("/file")
	defer networkfs_free(path)
	streamtest.Contents(t, func(t *testing.T, stalled *streamtest.Stalled) {
		manager.Attach(1, stalled)
		t.Cleanup(func() { stalled.Stop(); manager.DetachAll() })
	}, path, networkfs_openfile, networkfs_writefile)
}

// mountStalling mounts the real WebDAV driver on a server that stops
// answering, and mountStallingS3 the real S3 one.
func mountStalling(t *testing.T) func() {
	host, stop := streamtest.StallingHTTP(t)
	config := stringToC(fmt.Sprintf(`{"url":"http://%s","deadline_ms":"1000"}`, host))
	defer networkfs_free(config)
	if got := networkfs_mount(1, 5, config, nil); got != 0 {
		t.Fatalf("mount = %d, want 0", got)
	}
	t.Cleanup(func() { networkfs_unmount(1) })
	return stop
}

func mountStallingS3(t *testing.T) func() {
	host, stop := streamtest.StallingHTTP(t)
	config := stringToC(fmt.Sprintf(`{"endpoint":"%s","bucket":"bucket","access_key_id":"k","secret_access_key":"s","secure":"false","use_path_style":"true","deadline_ms":"1000"}`, host))
	defer networkfs_free(config)
	if got := networkfs_mount(1, 7, config, nil); got != 0 {
		t.Fatalf("mount = %d, want 0", got)
	}
	t.Cleanup(func() { networkfs_unmount(1) })
	return stop
}

func TestATransferWhoseServerStopsPartWayEndsAtItsDeadline(t *testing.T) {
	path := stringToC("/file")
	defer networkfs_free(path)
	for name, mount := range map[string]func(*testing.T) func(){"webdav": mountStalling, "s3": mountStallingS3} {
		t.Run(name, func(t *testing.T) {
			streamtest.Transfers(t, mount, path, networkfs_writefile, networkfs_openfile)
		})
	}
}

// A server that stops answering ends a conditional change at its deadline.
func TestConditionalChangesEndAtTheirDeadline(t *testing.T) {
	path, target, revision := stringToC("/file"), stringToC("/target"), stringToC(`"one"`)
	defer networkfs_free(path)
	defer networkfs_free(target)
	defer networkfs_free(revision)
	empty := noBytes(bytesFromC)
	streamtest.Each(t, mountStalling, map[string]func(*testing.T) int{
		"writefile_if": func(*testing.T) int { return int(networkfs_writefile_if(1, path, empty, revision)) },
		"writefile_if_revision": func(t *testing.T) int {
			created := revision
			got := int(networkfs_writefile_if_revision(1, path, empty, revision, &created))
			if created != nil {
				t.Error("a write that passed its deadline reported a revision")
			}
			return got
		},
		"remove_if": func(*testing.T) int { return int(networkfs_remove_if(1, path, revision)) },
		"rename_if": func(*testing.T) int { return int(networkfs_rename_if(1, path, target, revision, nil)) },
	})
}

// noBytes returns the zero of a C type that a test cannot name.
func noBytes[B, R any](func(B) (R, bool)) (empty B) { return empty }
