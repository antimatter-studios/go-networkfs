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
	defer s3_free(config)
	defer s3_free(path)
	streamtest.MountIDsAreIsolated(t, config, path,
		s3_mount, s3_unmount, s3_stat, s3_mount_secrets, stringFromC, s3_free)
}
