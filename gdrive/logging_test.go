package gdrive

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/logtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// listExpired lists the root of a mount whose access token has expired.
func listExpired(t *testing.T, ctx context.Context, f *fakeDrive) error {
	t.Helper()
	f.handle("GET /drive/v3/files", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer expired" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"files":[]}`)
	})
	d := &GDriveDriver{}
	if err := d.Mount(ctx, map[string]string{
		"client_id": "cid", "client_secret": "csecret", "refresh_token": "rtok",
		"access_token": "expired", "api_base_url": f.server.URL,
	}); err != nil {
		t.Fatalf("mount: %v", err)
	}
	defer func() { _ = d.Unmount(context.Background()) }()
	_, err := d.ListDir(context.Background(), "/")
	return err
}

func TestTokenRefreshIsLogged(t *testing.T) {
	log := logtest.New(t)
	if err := listExpired(t, api.WithLogger(context.Background(), log.Logger), newFakeDrive(t)); err != nil {
		t.Fatal(err)
	}
	log.Want(slog.LevelInfo, "token refreshed", "gdrive", "list_dir")
	if event := log.Want(slog.LevelWarn, "retrying", "gdrive", "list_dir"); event["status"] != 401.0 {
		t.Errorf("status = %v, want 401", event["status"])
	}
	log.WantNone("csecret", "rtok", "tok-1", "expired")
}

// The server's answer to a refused refresh may repeat the token it refused.
func TestFailedTokenRefreshIsLoggedWithoutTheAnswer(t *testing.T) {
	log, f := logtest.New(t), newFakeDrive(t)
	f.json("POST /token", http.StatusBadRequest, `{"error":"invalid_grant","error_description":"rtok was revoked"}`)
	if err := listExpired(t, api.WithLogger(context.Background(), log.Logger), f); err == nil {
		t.Fatal("ListDir succeeded without a token")
	}
	if event := log.Want(slog.LevelWarn, "token refresh failed", "gdrive", "list_dir"); event["status"] != 400.0 {
		t.Errorf("status = %v, want 400", event["status"])
	}
	log.WantNone("csecret", "rtok", "expired")
}

func TestTokenRefreshWithoutALoggerIsSilent(t *testing.T) {
	f := newFakeDrive(t)
	logtest.Silent(t, func() {
		if err := listExpired(t, context.Background(), f); err != nil {
			t.Fatal(err)
		}
	})
}
