package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestARefusedBufferFailsItsTransfer(t *testing.T) {
	streamtest.BadBuffer(t, mounts, streams, ftp_write, ftp_commit, ftp_read)
	streamtest.ReadAt(t, mounts, streams, ftp_read_at, ftp_free)
}

func TestConcurrentMounts(t *testing.T) {
	config := stringToC("{}")
	defer ftp_free(config)
	streamtest.ConcurrentMounts(t, mounts, func(d api.Driver) api.Driver {
		old := driver
		driver = d
		return old
	}, config, ftp_mount, ftp_unmount)
}

func TestARefusedMountLeavesTheLiveOne(t *testing.T) {
	empty := stringToC(`{}`)
	defer ftp_free(empty)
	bad := stringToC(`{"host":"h","port":"x"}`)
	defer ftp_free(bad)
	streamtest.RefusedMount(t, mounts, streams, ftp_mount, empty, bad)
}
