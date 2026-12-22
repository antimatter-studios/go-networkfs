package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestARefusedBufferFailsItsTransfer(t *testing.T) {
	streamtest.BadBuffer(t, mounts, streams, onedrive_write, onedrive_commit, onedrive_read)
	streamtest.ReadAt(t, mounts, streams, onedrive_read_at, onedrive_free)
}

func TestConcurrentMounts(t *testing.T) {
	config := stringToC("{}")
	defer onedrive_free(config)
	streamtest.ConcurrentMounts(t, mounts, func(d api.Driver) api.Driver {
		old := driver
		driver = d
		return old
	}, config, onedrive_mount, onedrive_unmount)
}

func TestARefusedMountLeavesTheLiveOne(t *testing.T) {
	empty := stringToC(`{}`)
	defer onedrive_free(empty)
	streamtest.RefusedMount(t, mounts, streams, onedrive_mount, empty)
}
