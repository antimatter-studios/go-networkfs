package secretservice

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

func TestOpenFailsWithoutABus(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "none"))
	for _, service := range []string{"", "test"} {
		if store, err := Open(context.Background(), service); err == nil {
			_ = store.Close()
			t.Errorf("Open(%q) succeeded without a bus", service)
		}
	}
}

func TestStoreRefusesAnUnusableSecret(t *testing.T) {
	s := &Store{service: "test"}
	if err := s.StoreSecret(context.Background(), "", []byte("x")); !errors.Is(err, api.ErrInvalidSecret) {
		t.Errorf("no name: %v", err)
	}
	if err := s.StoreSecret(context.Background(), "name", nil); !errors.Is(err, api.ErrInvalidSecret) {
		t.Errorf("no value: %v", err)
	}
}

func TestRefused(t *testing.T) {
	boom := errors.New("boom")
	for _, c := range []struct {
		name   string
		err    error
		prompt dbus.ObjectPath
		want   error
	}{
		{"done", nil, noObject, nil},
		{"a prompt", nil, "/org/freedesktop/secrets/prompt/p1", ErrLocked},
		{"the locked error", dbus.Error{Name: lockedError}, "", ErrLocked},
		{"another error", boom, "", boom},
	} {
		if got := refused(c.err, c.prompt); !errors.Is(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
