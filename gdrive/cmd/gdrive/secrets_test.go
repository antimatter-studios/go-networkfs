package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

func TestMountSecrets(t *testing.T) {
	d, real := &streamtest.SecretDriver{}, driver
	driver = d
	t.Cleanup(func() { mounts.DetachAll(); driver = real })
	streamtest.MountSecrets(t, d, gdrive_mount_secrets, stringToC, stringFromC, gdrive_free)
}
