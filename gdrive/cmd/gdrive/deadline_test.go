package main

import (
	"fmt"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// A server that accepts the connection and never answers holds a mount until
// its deadline, and no longer. A mount reports every failure as 1.
func TestAMountOfASilentServerEndsAtItsDeadline(t *testing.T) {
	host, port, stop := streamtest.SilentServer(t)
	config := stringToC(fmt.Sprintf(`{"client_id":"c","client_secret":"s","refresh_token":"r","api_base_url":"http://%s:%s","deadline_ms":"100"}`, host, port))
	defer gdrive_free(config)
	streamtest.Within(t, "mount", 1, stop, func() int { return int(gdrive_mount(1, config)) })
}

// The deadline here is deadline_ms in the mount config.
func TestCallsOnASilentServerReturn4AtTheirDeadline(t *testing.T) {
	h := streamtest.NewHung(t)
	real := driver
	driver = h
	t.Cleanup(func() { h.Stop(); mounts.DetachAll(); driver = real })
	config := stringToC(`{"deadline_ms":"100"}`)
	defer gdrive_free(config)
	if got := gdrive_mount(1, config); got != 0 {
		t.Fatalf("mount = %d, want 0", got)
	}
	path := stringToC("/file")
	defer gdrive_free(path)
	streamtest.Deadlines(t, h, path, gdrive_stat, gdrive_listdir, gdrive_openfile, gdrive_writefile,
		gdrive_mkdir, gdrive_remove, gdrive_rename, gdrive_free)
	streamtest.ThumbnailDeadline(t, h, path, gdrive_get_thumbnail, gdrive_free)
	streamtest.Within(t, "unmount", 4, h.Stop, func() int { return int(gdrive_unmount(1)) })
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
	defer gdrive_free(config)
	streamtest.Within(t, "mount", 1, late.Finish, func() int { return int(gdrive_mount(1, config)) })
	if driver == api.Driver(late) {
		t.Error("the archive still uses the driver that a late mount can change")
	}
}

// The deadline covers the contents of a file, not only opening it.
func TestAFileWhoseServerStopsPartWayEndsAtItsDeadline(t *testing.T) {
	config, path := stringToC(`{"deadline_ms":"100"}`), stringToC("/file")
	defer gdrive_free(config)
	defer gdrive_free(path)
	streamtest.Contents(t, func(t *testing.T, stalled *streamtest.Stalled) {
		real := driver
		driver = stalled
		t.Cleanup(func() { stalled.Stop(); mounts.DetachAll(); driver = real })
		if got := gdrive_mount(1, config); got != 0 {
			t.Fatalf("mount = %d, want 0", got)
		}
	}, path, gdrive_openfile, gdrive_writefile)
}
