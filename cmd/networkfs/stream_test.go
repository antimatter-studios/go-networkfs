package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

func TestARefusedBufferFailsItsTransfer(t *testing.T) {
	streamtest.BadBuffer(t, manager, streams, networkfs_write, networkfs_commit, networkfs_read)
	streamtest.ReadAt(t, manager, streams, networkfs_read_at, networkfs_free)
}
