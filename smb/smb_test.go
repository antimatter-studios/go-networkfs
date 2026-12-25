package smb

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestNameReturnsSMB(t *testing.T) {
	d := &SMBDriver{}
	if d.Name() != "smb" {
		t.Fatalf("Name() = %q, want %q", d.Name(), "smb")
	}
}

func TestRegisteredInGlobalRegistry(t *testing.T) {
	d, ok := api.GetDriver(DriverTypeID)
	if !ok {
		t.Fatalf("driver type %d not registered", DriverTypeID)
	}
	if d.Name() != "smb" {
		t.Fatalf("registry returned %q", d.Name())
	}
}

func TestDriverTypeID(t *testing.T) {
	if DriverTypeID != 3 {
		t.Fatalf("DriverTypeID = %d, want 3", DriverTypeID)
	}
}

func TestNotConnectedOperations(t *testing.T) {
	d := &SMBDriver{}
	if _, err := d.Stat(context.Background(), "/"); err == nil {
		t.Error("Stat should fail")
	}
	if _, err := d.ListDir(context.Background(), "/"); err == nil {
		t.Error("ListDir should fail")
	}
	if _, err := d.OpenFile(context.Background(), "/x"); err == nil {
		t.Error("OpenFile should fail")
	}
	if _, err := d.CreateFile(context.Background(), "/x"); err == nil {
		t.Error("CreateFile should fail")
	}
	if err := d.Mkdir(context.Background(), "/x"); err == nil {
		t.Error("Mkdir should fail")
	}
	if err := d.Remove(context.Background(), "/x"); err == nil {
		t.Error("Remove should fail")
	}
	if err := d.Rename(context.Background(), "/a", "/b"); err == nil {
		t.Error("Rename should fail")
	}
}

func TestMountValidation(t *testing.T) {
	d := &SMBDriver{}
	if err := d.Mount(context.Background(), map[string]string{}); err == nil {
		t.Error("missing host should fail")
	}
	if err := d.Mount(context.Background(), map[string]string{"host": "x"}); err == nil {
		t.Error("missing share should fail")
	}
	err := d.Mount(context.Background(), map[string]string{
		"host": "x", "share": "s", "user": "u", "port": "bad",
	})
	if err == nil {
		t.Error("invalid port should fail")
	}
}

// TestMountDialFailurePropagates ensures a failed TCP dial surfaces as a
// DriverError. Uses an unlikely port on localhost.
func TestMountDialFailurePropagates(t *testing.T) {
	d := &SMBDriver{}
	err := d.Mount(context.Background(), map[string]string{
		"host":  "127.0.0.1",
		"port":  "1", // reserved/unused on most systems
		"share": "x",
		"user":  "x",
		"pass":  "x",
	})
	if err == nil {
		_ = d.Unmount(context.Background())
		t.Fatal("dial to port 1 should fail")
	}
	var drvErr *api.DriverError
	if !errors.As(err, &drvErr) {
		t.Fatalf("expected DriverError, got %T: %v", err, err)
	}
}

// TestImplementsStatsProvider is a compile-time + runtime check that
// SMBDriver satisfies api.StatsProvider so MountManager's type-assert
// keeps working. The Snapshot is allowed to be zero before Mount; we
// just need the interface to be satisfied and Stats() to be callable.
func TestImplementsStatsProvider(t *testing.T) {
	var d any = &SMBDriver{}
	sp, ok := d.(api.StatsProvider)
	if !ok {
		t.Fatal("SMBDriver does not implement api.StatsProvider")
	}
	if got := sp.Stats(); got != nil {
		t.Errorf("Stats() before Mount = %v, want nil", got)
	}
}

// TestUnmountIsIdempotent verifies Unmount is safe to call multiple
// times and before/without Mount.
func TestUnmountIsIdempotent(t *testing.T) {
	d := &SMBDriver{}
	if err := d.Unmount(context.Background()); err != nil {
		t.Fatalf("unmount on unmounted driver: %v", err)
	}
	if err := d.Unmount(context.Background()); err != nil {
		t.Fatalf("second unmount: %v", err)
	}
}

func TestEncryptConfigValidation(t *testing.T) {
	d := &SMBDriver{}
	base := map[string]string{"host": "example.invalid", "share": "s", "user": "u"}
	for _, value := range []string{"", "off", "required"} {
		cfg := map[string]string{}
		for k, v := range base {
			cfg[k] = v
		}
		if value != "" {
			cfg["smb_encrypt"] = value
		}
		if err := d.CheckConfig(cfg); err != nil {
			t.Errorf("CheckConfig with smb_encrypt=%q = %v, want nil", value, err)
		}
	}
	for _, value := range []string{"bogus", "true", "yes", "preferred"} {
		cfg := map[string]string{}
		for k, v := range base {
			cfg[k] = v
		}
		cfg["smb_encrypt"] = value
		if err := d.CheckConfig(cfg); err == nil {
			t.Errorf("CheckConfig accepted invalid smb_encrypt=%q", value)
		}
	}
}

func TestMountRejectsInvalidEncryptionConfig(t *testing.T) {
	d := &SMBDriver{}
	err := d.Mount(context.Background(), map[string]string{
		"host":        "127.0.0.1",
		"port":        "1",
		"share":       "s",
		"user":        "u",
		"smb_encrypt": "bogus",
	})
	if err == nil {
		_ = d.Unmount(context.Background())
		t.Fatal("Mount accepted invalid smb_encrypt")
	}
	if !strings.Contains(err.Error(), "smb_encrypt") {
		t.Fatalf("error %q does not name smb_encrypt", err)
	}
}
