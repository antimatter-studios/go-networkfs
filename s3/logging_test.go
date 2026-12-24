package s3

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/logtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// statUnavailableOnce mounts a server that answers the first request for
// /file.txt with 503, and stats that file.
func statUnavailableOnce(t *testing.T, ctx context.Context) {
	t.Helper()
	var asked atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/file.txt") && asked.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		remountServer.Serve(w, r)
	}))
	defer server.Close()
	d := &S3Driver{}
	if err := d.Mount(ctx, remountServer.Config(server.URL)); err != nil {
		t.Fatalf("mount: %v", err)
	}
	defer func() { _ = d.Unmount(context.Background()) }()
	if _, err := d.Stat(context.Background(), "/file.txt"); err != nil {
		t.Fatal(err)
	}
	if asked.Load() != 2 {
		t.Fatalf("/file.txt was requested %d times, want 2", asked.Load())
	}
}

func TestRetryIsLogged(t *testing.T) {
	log := logtest.New(t)
	statUnavailableOnce(t, api.WithLogger(context.Background(), log.Logger))
	event := log.Want(slog.LevelWarn, "retrying", "s3", "stat")
	if event["status"] != 503.0 || event["attempt"] != 1.0 {
		t.Errorf("the retry does not give its status and attempt: %v", event)
	}
	log.WantNone(`"secret"`, "file.txt", "Signature", "Credential")
}

func TestRetryWithoutALoggerIsSilent(t *testing.T) {
	logtest.Silent(t, func() { statUnavailableOnce(t, context.Background()) })
}
