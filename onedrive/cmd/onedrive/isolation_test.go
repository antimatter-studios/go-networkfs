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
	defer onedrive_free(config)
	defer onedrive_free(path)
	streamtest.MountIDsAreIsolated(t, config, path,
		onedrive_mount, onedrive_unmount, onedrive_stat, onedrive_mount_secrets, stringFromC, onedrive_free)
}
