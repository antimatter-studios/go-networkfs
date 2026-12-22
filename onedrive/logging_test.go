package onedrive

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/logtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// failOnce answers the first Stat of /a.txt with status.
func failOnce(g *fakeGraph, status int) {
	failed := false
	g.handle("GET /v1.0/me/drive/root:/a.txt", func(w http.ResponseWriter, _ *http.Request) {
		if !failed {
			failed = true
			w.WriteHeader(status)
			return
		}
		_, _ = io.WriteString(w, `{"name":"a.txt","size":1}`)
	})
}

func statA(t *testing.T, ctx context.Context, g *fakeGraph) error {
	t.Helper()
	d := &OneDriveDriver{}
	if err := d.Mount(ctx, map[string]string{
		"client_id": "cid", "client_secret": "csecret", "refresh_token": "rtok", "api_base_url": g.server.URL,
	}); err != nil {
		t.Fatalf("mount: %v", err)
	}
	defer func() { _ = d.Unmount(context.Background()) }()
	_, err := d.Stat(context.Background(), "/a.txt")
	return err
}

func TestRetryIsLogged(t *testing.T) {
	g, log := newFakeGraph(t), logtest.New(t)
	failOnce(g, http.StatusServiceUnavailable)
	if err := statA(t, api.WithLogger(context.Background(), log.Logger), g); err != nil {
		t.Fatal(err)
	}
	event := log.Want(slog.LevelWarn, "retrying", "onedrive", "stat")
	if event["status"] != 503.0 || event["attempt"] != 1.0 || event["delay"] == nil {
		t.Errorf("the retry does not give its status, attempt and delay: %v", event)
	}
	log.WantNone("csecret", "rtok", "tok-1", "a.txt")
}

func TestTokenRefreshIsLogged(t *testing.T) {
	g, log := newFakeGraph(t), logtest.New(t)
	failOnce(g, http.StatusUnauthorized)
	if err := statA(t, api.WithLogger(context.Background(), log.Logger), g); err != nil {
		t.Fatal(err)
	}
	events := log.Events("token refreshed")
	if len(events) != 2 || events[0]["op"] != "mount" || events[1]["op"] != "stat" || events[1]["level"] != "INFO" {
		t.Errorf("want one refresh for the mount and one for the stat:\n%s", log.Text())
	}
	log.WantNone("csecret", "rtok", "tok-1", "tok-2")
}

// The server's answer to a refused refresh may repeat the token it refused.
func TestFailedTokenRefreshIsLoggedWithoutTheAnswer(t *testing.T) {
	g, log := newFakeGraph(t), logtest.New(t)
	failOnce(g, http.StatusUnauthorized)
	refused := false
	g.handle("POST /token", func(w http.ResponseWriter, _ *http.Request) {
		if refused {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"rtok was revoked"}`)
			return
		}
		refused = true
		_, _ = io.WriteString(w, `{"access_token":"tok-1","expires_in":3600}`)
	})
	if err := statA(t, api.WithLogger(context.Background(), log.Logger), g); err == nil {
		t.Fatal("Stat succeeded without a token")
	}
	if event := log.Want(slog.LevelWarn, "token refresh failed", "onedrive", "stat"); event["status"] != 400.0 {
		t.Errorf("status = %v, want 400", event["status"])
	}
	log.WantNone("csecret", "rtok", "tok-1")
}

func TestRetryWithoutALoggerIsSilent(t *testing.T) {
	g := newFakeGraph(t)
	failOnce(g, http.StatusServiceUnavailable)
	logtest.Silent(t, func() {
		if err := statA(t, context.Background(), g); err != nil {
			t.Fatal(err)
		}
	})
}
