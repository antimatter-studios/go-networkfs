package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

func TestMountIDsAreIsolated(t *testing.T) {
	real := driver
	driver = &streamtest.IsolationDriver{}
	t.Cleanup(func() { mounts.DetachAll(); driver = real })
	config := stringToC("{}")
	path := stringToC("/")
	defer dropbox_free(config)
	defer dropbox_free(path)
	streamtest.MountIDsAreIsolated(t, config, path,
		dropbox_mount, dropbox_unmount, dropbox_stat, dropbox_mount_secrets, stringFromC, dropbox_free)
}
