package ftp

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

func TestOperationsAreObserved(t *testing.T) {
	server := startFTPServer(t)
	if err := os.WriteFile(filepath.Join(server.rootDir, "file.txt"), []byte("contents of the file"), 0o600); err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(server.addr)
	if err != nil {
		t.Fatal(err)
	}
	config := map[string]string{"host": host, "port": port, "user": "admin", "pass": "admin"}
	streamtest.Observer(t, &FTPDriver{}, config, "/file.txt")
}
