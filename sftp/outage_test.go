package sftp

import (
	"net"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestIntegrationOutage(t *testing.T) {
	server := startSFTPServer(t)
	host, port, err := net.SplitHostPort(server.addr)
	if err != nil {
		t.Fatal(err)
	}
	streamtest.Outage(t, func() api.Driver { return &SFTPDriver{} }, map[string]string{
		"host": host, "port": port, "user": "test", "pass": "test", "root": server.rootDir, "insecure_host_key": "true",
	})
}
