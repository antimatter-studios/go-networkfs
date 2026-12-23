//go:build webdav_integration

package webdav

import (
	"context"
	"errors"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// Remove of a path that does not exist is api.ErrNotFound (#265).
func TestIntegrationRemoveOfAMissingPath(t *testing.T) {
	eachServer(t, func(t *testing.T, server integrationServer) {
		d, _, dir := integrationClients(t, server)
		path := dir + "/file.txt"
		save(t, d, path, []byte("x"))
		if err := d.Remove(context.Background(), path); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		for _, missing := range []string{path, dir + "/no/such/parent"} {
			if err := d.Remove(context.Background(), missing); !errors.Is(err, api.ErrNotFound) {
				t.Errorf("Remove(%q) = %v, want api.ErrNotFound", missing, err)
			}
		}
	})
}
