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
	defer smb_free(config)
	defer smb_free(path)
	streamtest.MountIDsAreIsolated(t, config, path,
		smb_mount, smb_unmount, smb_stat, smb_mount_secrets, stringFromC, smb_free)
}
