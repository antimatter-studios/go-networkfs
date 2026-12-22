package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestARefusedBufferFailsItsTransfer(t *testing.T) {
	streamtest.BadBuffer(t, mounts, streams, gdrive_write, gdrive_commit, gdrive_read)
	streamtest.ReadAt(t, mounts, streams, gdrive_read_at, gdrive_free)
}

func TestConcurrentMounts(t *testing.T) {
	config := stringToC("{}")
	defer gdrive_free(config)
	streamtest.ConcurrentMounts(t, mounts, func(d api.Driver) api.Driver {
		old := driver
		driver = d
		return old
	}, config, gdrive_mount, gdrive_unmount)
}

func TestARefusedMountLeavesTheLiveOne(t *testing.T) {
	empty := stringToC(`{}`)
	defer gdrive_free(empty)
	streamtest.RefusedMount(t, mounts, streams, gdrive_mount, empty)
}
