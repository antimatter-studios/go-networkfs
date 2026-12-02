package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

func TestARefusedBufferFailsItsTransfer(t *testing.T) {
	streamtest.BadBuffer(t, mounts, streams, onedrive_write, onedrive_commit, onedrive_read)
}
