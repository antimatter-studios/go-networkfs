package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestARefusedBufferFailsItsTransfer(t *testing.T) {
	streamtest.BadBuffer(t, mounts, streams, dropbox_write, dropbox_commit, dropbox_read)
	streamtest.ReadAt(t, mounts, streams, dropbox_read_at, dropbox_free)
}

func TestConcurrentMounts(t *testing.T) {
	config := stringToC("{}")
	defer dropbox_free(config)
	streamtest.ConcurrentMounts(t, mounts, func(d api.Driver) api.Driver {
		old := driver
		driver = d
		return old
	}, config, dropbox_mount, dropbox_unmount)
}

func TestARefusedMountLeavesTheLiveOne(t *testing.T) {
	empty := stringToC(`{}`)
	defer dropbox_free(empty)
	streamtest.RefusedMount(t, mounts, streams, dropbox_mount, empty)
}
