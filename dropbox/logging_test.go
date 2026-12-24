package dropbox

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/logtest"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// standIn answers Dropbox's token endpoint with status and body, and every
// other request with an empty listing.
type standIn struct {
	status int
	body   string
}

func (s standIn) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := http.StatusOK, `{"entries":[],"cursor":"","has_more":false}`
	if strings.HasSuffix(r.URL.Path, "/oauth2/token") {
		status, body = s.status, s.body
	}
	return &http.Response{
		StatusCode: status, Request: r, Body: io.NopCloser(strings.NewReader(body)),
		Header: http.Header{"Content-Type": {"application/json"}},
	}, nil
}

func listWithRefreshToken(t *testing.T, ctx context.Context, server standIn) error {
	t.Helper()
	original := http.DefaultTransport
	http.DefaultTransport = server
	defer func() { http.DefaultTransport = original }()
	d := &DropboxDriver{}
	if err := d.Mount(ctx, map[string]string{"app_key": "key", "refresh_token": "rtok"}); err != nil {
		t.Fatalf("mount: %v", err)
	}
	defer func() { _ = d.Unmount(context.Background()) }()
	_, err := d.ListDir(context.Background(), "/")
	return err
}

// The oauth2 library refreshes between operations' requests, so the event
// names no operation of the driver's.
func TestTokenRefreshIsLogged(t *testing.T) {
	log := logtest.New(t)
	granted := standIn{http.StatusOK, `{"access_token":"atok","token_type":"bearer","expires_in":14400}`}
	if err := listWithRefreshToken(t, api.WithLogger(context.Background(), log.Logger), granted); err != nil {
		t.Fatal(err)
	}
	log.Want(slog.LevelInfo, "token refreshed", "dropbox", "token_refresh")
	log.WantNone("rtok", "atok")
}

func TestFailedTokenRefreshIsLoggedWithoutTheAnswer(t *testing.T) {
	log := logtest.New(t)
	refused := standIn{http.StatusBadRequest, `{"error":"invalid_grant","error_description":"rtok was revoked"}`}
	if err := listWithRefreshToken(t, api.WithLogger(context.Background(), log.Logger), refused); err == nil {
		t.Fatal("ListDir succeeded without a token")
	}
	if event := log.Want(slog.LevelWarn, "token refresh failed", "dropbox", "token_refresh"); event["status"] != 400.0 {
		t.Errorf("status = %v, want 400", event["status"])
	}
	log.WantNone("rtok")
}
