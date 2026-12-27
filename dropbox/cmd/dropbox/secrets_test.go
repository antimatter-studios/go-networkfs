package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

func TestMountSecrets(t *testing.T) {
	d, real := &streamtest.SecretDriver{}, driver
	driver = d
	t.Cleanup(func() { mounts.DetachAll(); driver = real })
	streamtest.MountSecrets(t, d, dropbox_mount_secrets, stringToC, stringFromC, dropbox_free)
}

func TestMountSecretsHonorsItsDeadline(t *testing.T) {
	real := driver
	d := streamtest.NewSilentMount(t)
	driver = d
	t.Cleanup(func() { mounts.DetachAll(); driver = real })
	streamtest.MountSecretsDeadline(t, d, dropbox_mount_secrets, stringToC, dropbox_free)
}
