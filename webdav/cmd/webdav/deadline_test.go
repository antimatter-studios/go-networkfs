package main

import (
	"fmt"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

// A server that accepts the connection and never answers holds a mount until
// its deadline, and no longer. A mount reports every failure as 1.
func TestAMountOfASilentServerEndsAtItsDeadline(t *testing.T) {
	host, port, stop := streamtest.SilentServer(t)
	config := stringToC(fmt.Sprintf(`{"url":"http://%s:%s","deadline_ms":"100"}`, host, port))
	defer webdav_free(config)
	streamtest.Within(t, "mount", 1, stop, func() int { return int(webdav_mount(1, config)) })
}

// The deadline here is NETWORKFS_CALL_TIMEOUT_MS.
func TestCallsOnASilentServerReturn4AtTheirDeadline(t *testing.T) {
	h := streamtest.NewHung(t)
	t.Setenv("NETWORKFS_CALL_TIMEOUT_MS", "100")
	mounts.Attach(1, h)
	t.Cleanup(func() { h.Stop(); mounts.DetachAll() })
	path := stringToC("/file")
	defer webdav_free(path)
	streamtest.Deadlines(t, h, path, webdav_stat, webdav_listdir, webdav_openfile, webdav_writefile,
		webdav_mkdir, webdav_remove, webdav_rename, webdav_free)
	streamtest.Within(t, "unmount", 4, h.Stop, func() int { return int(webdav_unmount(1)) })
}
