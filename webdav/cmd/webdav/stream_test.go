package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

func TestARefusedBufferFailsItsTransfer(t *testing.T) {
	streamtest.BadBuffer(t, mounts, streams, webdav_write, webdav_commit, webdav_read)
	streamtest.ReadAt(t, mounts, streams, webdav_read_at, webdav_free)
}
