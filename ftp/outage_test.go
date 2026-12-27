package ftp

import (
	"net"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestIntegrationOutage(t *testing.T) {
	host, port, err := net.SplitHostPort(startFTPServer(t).addr)
	if err != nil {
		t.Fatal(err)
	}
	streamtest.Outage(t, func() api.Driver { return &FTPDriver{} }, map[string]string{
		"host": host, "port": port, "user": "admin", "pass": "admin", "root": "/",
	})
}
