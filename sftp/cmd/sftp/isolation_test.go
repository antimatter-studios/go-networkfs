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
	defer sftp_free(config)
	defer sftp_free(path)
	streamtest.MountIDsAreIsolated(t, config, path,
		sftp_mount, sftp_unmount, sftp_stat, sftp_mount_secrets, stringFromC, sftp_free)
}
