package webdav

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// RenameOver replaces an existing target in one request (#186).
func TestRenameOverReplacesExistingTarget(t *testing.T) {
	url, root := startWebDAVServer(t)
	if err := os.WriteFile(filepath.Join(root, "old.txt"), []byte("new contents"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "target.txt"), []byte("old contents"), 0600); err != nil {
		t.Fatal(err)
	}
	d := mount(t, url)
	if err := d.RenameOver(context.Background(), "/old.txt", "/target.txt"); err != nil {
		t.Fatalf("RenameOver: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "target.txt"))
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(got) != "new contents" {
		t.Errorf("target holds %q; want %q", got, "new contents")
	}
	if _, err := os.Stat(filepath.Join(root, "old.txt")); !os.IsNotExist(err) {
		t.Errorf("source still exists: %v", err)
	}
}

// RenameOver is one MOVE with Overwrite: T and no If header, never a DELETE
// followed by a rename.
func TestRenameOverSendsOneReplacingMove(t *testing.T) {
	url, requests := recordingServer(t, http.StatusNoContent)
	d := mount(t, url)
	if err := d.RenameOver(context.Background(), "/a.txt", "/b.txt"); err != nil {
		t.Fatalf("RenameOver: %v", err)
	}
	got := requests()
	want := []recordedRequest{{"MOVE", "/a.txt", url + "/b.txt", "T", ""}}
	if len(got) != 1 || got[0] != want[0] {
		t.Errorf("requests = %+v; want %+v", got, want)
	}
}
