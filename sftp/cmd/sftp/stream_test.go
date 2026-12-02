package main

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

func TestARefusedBufferFailsItsTransfer(t *testing.T) {
	streamtest.BadBuffer(t, mounts, streams, sftp_write, sftp_commit, sftp_read)
}
