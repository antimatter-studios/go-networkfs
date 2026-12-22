package webdav

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/logtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// renameWithoutParent renames onto a path whose parent the server lacks until
// an MKCOL creates it, so the MOVE has to be sent twice.
func renameWithoutParent(t *testing.T, ctx context.Context) {
	t.Helper()
	created := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "MKCOL":
			created = true
			w.WriteHeader(http.StatusCreated)
		case "MOVE":
			if !created {
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusCreated)
		}
	}))
	defer server.Close()
	d := &WebDAVDriver{}
	if err := d.Mount(ctx, map[string]string{"url": server.URL, "user": "someone", "pass": "hunter2"}); err != nil {
		t.Fatalf("mount: %v", err)
	}
	defer func() { _ = d.Unmount(context.Background()) }()
	if err := d.Rename(context.Background(), "/a.txt", "/new/a.txt"); err != nil {
		t.Fatal(err)
	}
}

func TestRetryIsLogged(t *testing.T) {
	log := logtest.New(t)
	renameWithoutParent(t, api.WithLogger(context.Background(), log.Logger))
	if event := log.Want(slog.LevelWarn, "retrying", "webdav", "rename"); event["status"] != 409.0 {
		t.Errorf("status = %v, want 409", event["status"])
	}
	log.WantNone("hunter2", "someone", "a.txt")
}

func TestRetryWithoutALoggerIsSilent(t *testing.T) {
	logtest.Silent(t, func() { renameWithoutParent(t, context.Background()) })
}
