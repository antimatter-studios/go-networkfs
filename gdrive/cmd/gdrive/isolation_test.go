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
	defer gdrive_free(config)
	defer gdrive_free(path)
	streamtest.MountIDsAreIsolated(t, config, path,
		gdrive_mount, gdrive_unmount, gdrive_stat, gdrive_mount_secrets, stringFromC, gdrive_free)
}
