package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFixtureNodeLimitAndRemoval(t *testing.T) {
	s := newStore()
	for i := 1; i < fixtureNodeLimit; i++ {
		if n := s.put(httptest.NewRecorder(), fmt.Sprint(i), false, []byte{1}); n == nil {
			t.Fatalf("put %d failed below the limit", i)
		}
	}
	w := httptest.NewRecorder()
	if s.put(w, "/extra", true, nil) != nil || w.Code != http.StatusInsufficientStorage {
		t.Fatalf("extra fixture node status = %d", w.Code)
	}
	if !s.remove("/2") || s.bytes != fixtureNodeLimit-2 {
		t.Fatalf("removing a node left %d bytes", s.bytes)
	}
	if s.put(httptest.NewRecorder(), "/extra", true, nil) == nil {
		t.Fatal("removal did not free a node")
	}
}

func TestFixtureUploadRangesBoundStorage(t *testing.T) {
	s := newStore()
	mux := http.NewServeMux()
	registerUpload(mux, s)
	for _, tc := range []struct {
		ranges string
		body   string
		status int
	}{
		{fmt.Sprintf("bytes 0-0/%d", fixtureBodyLimit+1), "x", http.StatusRequestEntityTooLarge},
		{"bytes 0-1/4", "ab", http.StatusAccepted},
		{"bytes 0-1/4", "ab", http.StatusConflict},
		{"bytes 2-3/4", "c", http.StatusBadRequest},
		{"bytes 2-3/4", "cd", http.StatusCreated},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPut, "/onedrive/upload?path=/file", strings.NewReader(tc.body))
		r.Header.Set("Content-Range", tc.ranges)
		mux.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("range %s: got status %d, want %d", tc.ranges, w.Code, tc.status)
		}
	}
	if n, ok := s.get("/file"); !ok || string(n.body) != "abcd" {
		t.Fatalf("unexpected stored file: %+v", n)
	}
}
