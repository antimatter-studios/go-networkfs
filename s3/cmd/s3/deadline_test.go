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
	config := stringToC(fmt.Sprintf(`{"endpoint":"%s:%s","bucket":"bucket","access_key_id":"k","secret_access_key":"s","secure":"false","deadline_ms":"100"}`, host, port))
	defer s3_free(config)
	streamtest.Within(t, "mount", 1, stop, func() int { return int(s3_mount(1, config)) })
}

// The deadline here is deadline_ms in the mount config.
func TestCallsOnASilentServerReturn4AtTheirDeadline(t *testing.T) {
	h := streamtest.NewHung(t)
	real := driver
	driver = h
	t.Cleanup(func() { h.Stop(); mounts.DetachAll(); driver = real })
	config := stringToC(`{"deadline_ms":"100"}`)
	defer s3_free(config)
	if got := s3_mount(1, config); got != 0 {
		t.Fatalf("mount = %d, want 0", got)
	}
	path := stringToC("/file")
	defer s3_free(path)
	streamtest.Deadlines(t, h, path, s3_stat, s3_listdir, s3_openfile, s3_writefile,
		s3_mkdir, s3_remove, s3_rename, s3_free)
	out, message := stringToC(""), stringToC("")
	s3_free(out)
	s3_free(message)
	out, message = nil, nil
	streamtest.Within(t, "checksum", 4, h.Stop, func() int { return int(s3_checksum(1, path, path, &out, &message)) })
	s3_free(out)
	s3_free(message)
	streamtest.Within(t, "unmount", 4, h.Stop, func() int { return int(s3_unmount(1)) })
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
	defer s3_free(config)
	streamtest.Within(t, "mount", 1, late.Finish, func() int { return int(s3_mount(1, config)) })
	if driver == api.Driver(late) {
		t.Error("the archive still uses the driver that a late mount can change")
	}
}

// The deadline covers the contents of a file, not only opening it.
func TestAFileWhoseServerStopsPartWayEndsAtItsDeadline(t *testing.T) {
	config, path := stringToC(`{"deadline_ms":"100"}`), stringToC("/file")
	defer s3_free(config)
	defer s3_free(path)
	streamtest.Contents(t, func(t *testing.T, stalled *streamtest.Stalled) {
		real := driver
		driver = stalled
		t.Cleanup(func() { stalled.Stop(); mounts.DetachAll(); driver = real })
		if got := s3_mount(1, config); got != 0 {
			t.Fatalf("mount = %d, want 0", got)
		}
	}, path, s3_openfile, s3_writefile)
}

// The same, with the real driver and a server that stops answering.
func TestAnObjectWhoseServerStopsPartWayEndsAtItsDeadline(t *testing.T) {
	path := stringToC("/file")
	defer s3_free(path)
	streamtest.Transfers(t, func(t *testing.T) func() {
		host, stop := streamtest.StallingHTTP(t)
		config := stringToC(fmt.Sprintf(`{"endpoint":"%s","bucket":"bucket","access_key_id":"k","secret_access_key":"s","secure":"false","use_path_style":"true","deadline_ms":"1000"}`, host))
		defer s3_free(config)
		if got := s3_mount(1, config); got != 0 {
			t.Fatalf("mount = %d, want 0", got)
		}
		t.Cleanup(func() { s3_unmount(1) })
		return stop
	}, path, s3_writefile, s3_openfile)
}
