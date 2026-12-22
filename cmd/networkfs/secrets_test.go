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
		manager.DetachAll()
		api.RegisterDriver(webdav.DriverTypeID, func() api.Driver { return &webdav.WebDAVDriver{} })
	})
	streamtest.MountSecrets(t, d, streamtest.ForDriverType(webdav.DriverTypeID, networkfs_mount_secrets), stringToC, stringFromC, networkfs_free)
}
