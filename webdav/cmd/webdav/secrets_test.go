package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/antimatter-studios/go-networkfs/webdav"
)

func TestMountSecrets(t *testing.T) {
	d := &streamtest.SecretDriver{}
	api.RegisterDriver(webdav.DriverTypeID, func() api.Driver { return d })
	t.Cleanup(func() {
		mounts.DetachAll()
		api.RegisterDriver(webdav.DriverTypeID, func() api.Driver { return &webdav.WebDAVDriver{} })
	})
	streamtest.MountSecrets(t, d, webdav_mount_secrets, stringToC, stringFromC, webdav_free)
}

func TestMountSecretsHonorsItsDeadline(t *testing.T) {
	d := streamtest.NewSilentMount(t)
	api.RegisterDriver(webdav.DriverTypeID, func() api.Driver { return d })
	t.Cleanup(func() {
		mounts.DetachAll()
		api.RegisterDriver(webdav.DriverTypeID, func() api.Driver { return &webdav.WebDAVDriver{} })
	})
	streamtest.MountSecretsDeadline(t, d, webdav_mount_secrets, stringToC, webdav_free)
}
