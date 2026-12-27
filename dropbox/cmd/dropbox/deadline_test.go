package main

import (
	"fmt"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// Dropbox mounts without a request, so the first call is the one that meets a
// server that accepts the connection and never answers.
func TestACallToASilentServerEndsAtItsDeadline(t *testing.T) {
	host, port, stop := streamtest.SilentServer(t)
	config := stringToC(fmt.Sprintf(`{"access_token":"t","api_base_url":"http://%s:%s","deadline_ms":"100"}`, host, port))
	defer dropbox_free(config)
	if got := dropbox_mount(1, config); got != 0 {
		t.Fatalf("mount = %d, want 0", got)
	}
	defer dropbox_unmount(1)
	path := stringToC("/file")
	defer dropbox_free(path)
	out := stringToC("")
	dropbox_free(out)
	out = nil
	streamtest.Within(t, "stat", 4, stop, func() int { return int(dropbox_stat(1, path, &out)) })
	dropbox_free(out)
}

// The deadline here is deadline_ms in the mount config.
func TestCallsOnASilentServerReturn4AtTheirDeadline(t *testing.T) {
	h := streamtest.NewHung(t)
	real := driver
	driver = h
	t.Cleanup(func() { h.Stop(); mounts.DetachAll(); driver = real })
	config := stringToC(`{"deadline_ms":"100"}`)
	defer dropbox_free(config)
	if got := dropbox_mount(1, config); got != 0 {
		t.Fatalf("mount = %d, want 0", got)
	}
	path := stringToC("/file")
	defer dropbox_free(path)
	streamtest.Deadlines(t, h, path, dropbox_stat, dropbox_listdir, dropbox_openfile, dropbox_writefile,
		dropbox_mkdir, dropbox_remove, dropbox_rename, dropbox_free)
	out, message := stringToC(""), stringToC("")
	dropbox_free(out)
	dropbox_free(message)
	out, message = nil, nil
	streamtest.Within(t, "checksum", 4, h.Stop, func() int { return int(dropbox_checksum(1, path, path, &out, &message)) })
	dropbox_free(out)
	dropbox_free(message)
	streamtest.ThumbnailDeadline(t, h, path, dropbox_get_thumbnail, dropbox_free)
	streamtest.Within(t, "unmount", 4, h.Stop, func() int { return int(dropbox_unmount(1)) })
}

// A mount whose deadline has passed may still finish connecting. The archive
// has one driver, so that connection must not take the place of what a later
// mount connected.
func TestAMountPastItsDeadlineCannotReplaceALaterOne(t *testing.T) {
	real := driver
	late := streamtest.NewLateMount(t)
	driver = late
	t.Cleanup(func() { late.Finish(); mounts.DetachAll(); driver = real })
	config := stringToC(`{"deadline_ms":"100"}`)
	defer dropbox_free(config)
	streamtest.Within(t, "mount", 1, late.Finish, func() int { return int(dropbox_mount(1, config)) })
	if driver == api.Driver(late) {
		t.Error("the archive still uses the driver that a late mount can change")
	}
}

// The deadline covers the contents of a file, not only opening it.
func TestAFileWhoseServerStopsPartWayEndsAtItsDeadline(t *testing.T) {
	config, path := stringToC(`{"deadline_ms":"100"}`), stringToC("/file")
	defer dropbox_free(config)
	defer dropbox_free(path)
	streamtest.Contents(t, func(t *testing.T, stalled *streamtest.Stalled) {
		real := driver
		driver = stalled
		t.Cleanup(func() { stalled.Stop(); mounts.DetachAll(); driver = real })
		if got := dropbox_mount(1, config); got != 0 {
			t.Fatalf("mount = %d, want 0", got)
		}
	}, path, dropbox_openfile, dropbox_writefile)
}
