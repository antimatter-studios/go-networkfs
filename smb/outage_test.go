//go:build smb_integration

package smb

import (
	"strconv"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestIntegrationOutage(t *testing.T) {
	config := requireEnv(t)
	port, err := portFrom(config)
	if err != nil {
		t.Fatal(err)
	}
	config["port"] = strconv.Itoa(port)
	streamtest.Outage(t, func() api.Driver { return &SMBDriver{} }, config)
}
