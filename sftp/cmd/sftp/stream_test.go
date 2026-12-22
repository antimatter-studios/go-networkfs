package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestARefusedBufferFailsItsTransfer(t *testing.T) {
	streamtest.BadBuffer(t, mounts, streams, sftp_write, sftp_commit, sftp_read)
	streamtest.ReadAt(t, mounts, streams, sftp_read_at, sftp_free)
}

func TestConcurrentMounts(t *testing.T) {
	config := stringToC("{}")
	defer sftp_free(config)
	streamtest.ConcurrentMounts(t, mounts, func(d api.Driver) api.Driver {
		old := driver
		driver = d
		return old
	}, config, sftp_mount, sftp_unmount)
}

func TestARefusedMountLeavesTheLiveOne(t *testing.T) {
	empty := stringToC(`{}`)
	defer sftp_free(empty)
	bad := stringToC(`{"host":"h","port":"x"}`)
	defer sftp_free(bad)
	streamtest.RefusedMount(t, mounts, streams, sftp_mount, empty, bad)
}
