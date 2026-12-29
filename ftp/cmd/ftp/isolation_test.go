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
	defer ftp_free(config)
	defer ftp_free(path)
	streamtest.MountIDsAreIsolated(t, config, path,
		ftp_mount, ftp_unmount, ftp_stat, ftp_mount_secrets, stringFromC, ftp_free)
}
