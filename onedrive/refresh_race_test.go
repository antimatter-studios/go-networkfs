package onedrive

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Microsoft rotates the refresh token on every refresh. Concurrent refreshes
// that both read the same token can each be issued a new one, and whichever
// finishes last overwrites the other. Serialized refreshes must present each
// newly issued token in order, and the final token must be the last issued.
func TestConcurrentTokenRefreshesDoNotReuseARefreshToken(t *testing.T) {
	var mu sync.Mutex
	var submitted []string
	var requests int
	secondRequestArrived := make(chan struct{})
	var secondOnce sync.Once

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		token := r.PostForm.Get("refresh_token")
		mu.Lock()
		requests++
		n := requests
		submitted = append(submitted, token)
		mu.Unlock()

		if n == 2 {
			// Hold the first refresh open so a second refresh racing it
			// reaches the token endpoint while this one is still in flight.
			select {
			case <-secondRequestArrived:
			case <-time.After(500 * time.Millisecond):
			}
		}
		if n == 3 {
			secondOnce.Do(func() { close(secondRequestArrived) })
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"tok-%d","refresh_token":"rtok-%d","expires_in":3600}`, n, n)
	}))
	defer server.Close()

	ctx := context.Background()
	driver := &OneDriveDriver{}
	if err := driver.Mount(ctx, map[string]string{
		"client_id":     "cid",
		"client_secret": "secret",
		"refresh_token": "rtok-old",
		"api_base_url":  server.URL,
	}); err != nil {
		t.Fatalf("mount: %v", err)
	}
	defer func() { _ = driver.Unmount(ctx) }()

	m, release := driver.mounts.Acquire()
	if m == nil {
		t.Fatal("mount is not available")
	}
	defer release()

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = m.refresh(ctx)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("refresh %d: %v", i, err)
		}
	}

	mu.Lock()
	got := append([]string(nil), submitted...)
	mu.Unlock()
	want := []string{"rtok-old", "rtok-1", "rtok-2"}
	if len(got) != len(want) {
		t.Fatalf("token endpoint saw %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("token request %d used refresh_token %q, want %q", i, got[i], want[i])
		}
	}
	if final := driver.RefreshToken(); final != "rtok-3" {
		t.Errorf("final refresh token = %q, want rtok-3", final)
	}
}
