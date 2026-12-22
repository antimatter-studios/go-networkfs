package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestARefusedBufferFailsItsTransfer(t *testing.T) {
	streamtest.BadBuffer(t, mounts, streams, smb_write, smb_commit, smb_read)
	streamtest.ReadAt(t, mounts, streams, smb_read_at, smb_free)
}

func TestConcurrentMounts(t *testing.T) {
	config := stringToC("{}")
	defer smb_free(config)
	streamtest.ConcurrentMounts(t, mounts, func(d api.Driver) api.Driver {
		old := driver
		driver = d
		return old
	}, config, smb_mount, smb_unmount)
}

func TestARefusedMountLeavesTheLiveOne(t *testing.T) {
	empty := stringToC(`{}`)
	defer smb_free(empty)
	bad := stringToC(`{"host":"h","share":"s","port":"x"}`)
	defer smb_free(bad)
	streamtest.RefusedMount(t, mounts, streams, smb_mount, empty, bad)
}
