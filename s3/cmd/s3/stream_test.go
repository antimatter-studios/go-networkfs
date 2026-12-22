package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestARefusedBufferFailsItsTransfer(t *testing.T) {
	streamtest.BadBuffer(t, mounts, streams, s3_write, s3_commit, s3_read)
	streamtest.ReadAt(t, mounts, streams, s3_read_at, s3_free)
}

func TestConcurrentMounts(t *testing.T) {
	config := stringToC("{}")
	defer s3_free(config)
	streamtest.ConcurrentMounts(t, mounts, func(d api.Driver) api.Driver {
		old := driver
		driver = d
		return old
	}, config, s3_mount, s3_unmount)
}

func TestARefusedMountLeavesTheLiveOne(t *testing.T) {
	empty := stringToC(`{}`)
	defer s3_free(empty)
	bad := stringToC(`{"endpoint":"not an endpoint","bucket":"b","access_key_id":"a","secret_access_key":"s"}`)
	defer s3_free(bad)
	streamtest.RefusedMount(t, mounts, streams, s3_mount, empty, bad)
}
