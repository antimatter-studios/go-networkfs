//go:build s3_integration

package s3

import (
	"context"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestIntegrationRemount(t *testing.T) {
	config := requireEnv(t)
	ensureBucket(t, config)
	t.Run("idle", func(t *testing.T) {
		scheme := "http"
		if !strings.EqualFold(config["secure"], "false") {
			scheme = "https"
		}
		backend := &url.URL{Scheme: scheme, Host: config["endpoint"]}
		proxy := httptest.NewUnstartedServer(httputil.NewSingleHostReverseProxy(backend))
		closed := make(chan struct{}, 1)
		proxy.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateClosed {
				select {
				case closed <- struct{}{}:
				default:
				}
			}
		}
		proxy.Start()
		defer proxy.Close()

		old := maps.Clone(config)
		old["endpoint"] = proxy.Listener.Addr().String()
		old["secure"] = "false"
		driver := &S3Driver{}
		defer driver.Unmount(context.Background(), 1)
		if err := driver.Mount(context.Background(), 1, old); err != nil {
			t.Fatal(err)
		}
		if err := driver.Mount(context.Background(), 1, config); err != nil {
			t.Fatal(err)
		}
		select {
		case <-closed:
		case <-time.After(time.Second):
			t.Error("old HTTP connection stayed open")
		}
	})

	t.Run("active", func(t *testing.T) {
		driver := mountIntegration(t)
		path := uniqueDir(t)
		defer driver.Remove(context.Background(), 1, path)
		writer, err := driver.CreateFile(context.Background(), 1, path)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Close()
		if _, err := io.WriteString(writer, "old mount"); err != nil {
			t.Fatal(err)
		}
		next := maps.Clone(config)
		next["prefix"] = normalizePrefix(config["prefix"]) + "new-mount"
		if err := driver.Mount(context.Background(), 1, next); err != nil {
			t.Fatal(err)
		}
		defer driver.Remove(context.Background(), 1, path)
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := driver.Stat(context.Background(), 1, path); err == nil {
			t.Error("old upload was written to the replacement mount")
		}
		if err := driver.Mount(context.Background(), 1, config); err != nil {
			t.Fatal(err)
		}
		if info, err := driver.Stat(context.Background(), 1, path); err != nil || info.Size != int64(len("old mount")) {
			t.Errorf("stat on original mount: %+v, %v", info, err)
		}
	})

	t.Run("failure", func(t *testing.T) {
		driver := mountIntegration(t)
		stats := driver.Stats()
		path := uniqueDir(t)
		writeFile(t, driver, path, []byte("old mount"))
		defer driver.Remove(context.Background(), 1, path)
		bad := maps.Clone(config)
		bad["bucket"] = "go-networkfs-remount-missing"
		if err := driver.Mount(context.Background(), 1, bad); err == nil {
			t.Fatal("remount with missing bucket succeeded")
		}
		if driver.Stats() != stats {
			t.Error("failed remount replaced the counters")
		}
		if _, err := driver.Stat(context.Background(), 1, path); err != nil {
			t.Errorf("stat on original mount: %v", err)
		}
	})
}
