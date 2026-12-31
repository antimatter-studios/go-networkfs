package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

var (
	_ Secret         = (*MemorySecret)(nil)
	_ BufferRevealer = (*MemorySecret)(nil)
)

func TestMemorySecretRevealIntoWritesTheCallersBuffer(t *testing.T) {
	s := NewMemorySecret([]byte("placeholder"))
	dst := []byte("xxxxxxxxxxxxxxxxxxxxxxxx")
	n, err := s.RevealInto(dst)
	if err != nil {
		t.Fatalf("RevealInto: %v", err)
	}
	if n != len("placeholder") || string(dst[:n]) != "placeholder" {
		t.Fatalf("RevealInto wrote %d bytes %q, want placeholder", n, dst[:n])
	}
	clear(dst)
	if got := s.Reveal(); got != "placeholder" {
		t.Errorf("clearing the caller's buffer changed the secret to %q", got)
	}
	s.Zero()
	n, err = s.RevealInto(dst)
	if err != nil || n != 0 {
		t.Errorf("RevealInto after Zero = %d, %v; want 0, nil", n, err)
	}
}

func TestMemorySecretRevealIntoRefusesAShortBuffer(t *testing.T) {
	s := NewMemorySecret([]byte("placeholder"))
	dst := []byte("abc")
	n, err := s.RevealInto(dst)
	if !errors.Is(err, ErrShortBuffer) || n != 0 {
		t.Fatalf("RevealInto into a short buffer = %d, %v; want 0, ErrShortBuffer", n, err)
	}
	if string(dst) != "abc" {
		t.Errorf("a short buffer was partially written: %q", dst)
	}
}

// revealOnlySecret implements Secret without the byte-slice capability, as a
// host's own credential store might.
type revealOnlySecret struct{ value string }

func (s revealOnlySecret) Reveal() string { return s.value }
func (s revealOnlySecret) Zero()          {}

func TestRevealIntoUsesTheBufferCapabilityOrFallsBackToReveal(t *testing.T) {
	for name, secret := range map[string]Secret{
		"memory": NewMemorySecret([]byte("placeholder")),
		"reveal": revealOnlySecret{"placeholder"},
	} {
		dst := make([]byte, len("placeholder"))
		n, err := RevealInto(secret, dst)
		if err != nil || n != len("placeholder") || string(dst) != "placeholder" {
			t.Errorf("%s: RevealInto = %d, %q, %v; want placeholder", name, n, dst, err)
		}
		short := make([]byte, 3)
		n, err = RevealInto(secret, short)
		if !errors.Is(err, ErrShortBuffer) || n != 0 {
			t.Errorf("%s: RevealInto into a short buffer = %d, %v; want 0, ErrShortBuffer", name, n, err)
		}
	}
	if _, err := RevealInto(nil, make([]byte, 4)); !errors.Is(err, ErrInvalidSecret) {
		t.Errorf("RevealInto(nil) = %v, want ErrInvalidSecret", err)
	}
}

func TestMemorySecretZeroWipesItsBackingBytes(t *testing.T) {
	backing := []byte("placeholder")
	s := NewMemorySecret(backing)
	if got := s.Reveal(); got != "placeholder" {
		t.Fatalf("Reveal = %q, want the value", got)
	}
	s.Zero()
	for i, b := range backing {
		if b != 0 {
			t.Fatalf("byte %d of the backing array is %d after Zero", i, b)
		}
	}
	if got := s.Reveal(); got != "" {
		t.Errorf("Reveal after Zero = %q, want empty", got)
	}
	s.Zero()
}

func TestMemorySecretIsNotPrintedOrMarshalled(t *testing.T) {
	s := NewMemorySecret([]byte("placeholder"))
	encoded, err := json.Marshal(map[string]Secret{"pass": s})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	printed := []string{string(encoded)}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		printed = append(printed, fmt.Sprintf(verb, s))
	}
	for _, out := range printed {
		if strings.Contains(out, "placeholder") || strings.Contains(out, "706c616365") || strings.Contains(out, "112 108") {
			t.Errorf("the value is printed: %s", out)
		}
	}
}

// secretDriver records the config it is mounted with.
type secretDriver struct {
	Driver
	mounts int
	seen   map[string]string
	live   map[string]string
	err    error
}

func (d *secretDriver) Mount(_ context.Context, config map[string]string) error {
	d.mounts++
	d.live = config
	d.seen = map[string]string{}
	for k, v := range config {
		d.seen[k] = v
	}
	return d.err
}

func (d *secretDriver) Unmount(context.Context) error { return nil }

func TestMountWithSecretsGivesTheDriverItsCredentials(t *testing.T) {
	for _, refused := range []error{nil, errors.New("refused")} {
		d := &secretDriver{err: refused}
		config := map[string]string{"host": "h", "user": "u"}
		secret := NewMemorySecret([]byte("placeholder"))
		err := MountWithSecrets(context.Background(), d, config, Secrets{"pass": secret})
		if !errors.Is(err, refused) {
			t.Fatalf("MountWithSecrets = %v, want %v", err, refused)
		}
		if d.seen["host"] != "h" || d.seen["user"] != "u" || d.seen["pass"] != "placeholder" {
			t.Errorf("the driver was mounted with %d keys, not the config and its secret", len(d.seen))
		}
		if _, ok := config["pass"]; ok {
			t.Error("the caller's config holds the credential")
		}
		if _, ok := d.live["pass"]; ok {
			t.Error("the merged config still holds the credential after the mount")
		}
		if secret.Reveal() != "placeholder" {
			t.Error("the caller's secret was wiped: it belongs to the caller")
		}
	}
}

func TestMountWithSecretsRefusesAnUnusableSecret(t *testing.T) {
	wiped := NewMemorySecret([]byte("placeholder"))
	wiped.Zero()
	for name, tc := range map[string]struct {
		config  map[string]string
		secrets Secrets
	}{
		"in both places": {map[string]string{"pass": "plain"}, Secrets{"pass": NewMemorySecret([]byte("placeholder"))}},
		"wiped":          {nil, Secrets{"pass": wiped}},
		"nil":            {nil, Secrets{"pass": nil}},
		"without a key":  {nil, Secrets{"": NewMemorySecret([]byte("placeholder"))}},
	} {
		d := &secretDriver{}
		err := MountWithSecrets(context.Background(), d, tc.config, tc.secrets)
		if !errors.Is(err, ErrInvalidSecret) {
			t.Errorf("%s: MountWithSecrets = %v, want ErrInvalidSecret", name, err)
		}
		if err != nil && (strings.Contains(err.Error(), "placeholder") || strings.Contains(err.Error(), "plain")) {
			t.Errorf("%s: the error holds a credential", name)
		}
		if d.mounts != 0 {
			t.Errorf("%s: the driver was mounted", name)
		}
	}
}

func TestMountManagerMountsWithSecrets(t *testing.T) {
	const driverType = 918901
	d := &secretDriver{}
	RegisterDriver(driverType, func() Driver { return d })
	t.Cleanup(func() { delete(registry, driverType) })
	m := NewMountManager()
	secrets := Secrets{"pass": NewMemorySecret([]byte("placeholder"))}
	if err := m.MountWithSecrets(context.Background(), 7, driverType, nil, secrets); err != nil {
		t.Fatalf("MountWithSecrets: %v", err)
	}
	if d.seen["pass"] != "placeholder" {
		t.Error("the driver did not get its secret")
	}
	if got, ok := m.Get(7); !ok || got != Driver(d) {
		t.Error("the mount is not recorded")
	}
	if err := m.MountWithSecrets(context.Background(), 7, driverType+1, nil, secrets); !errors.Is(err, ErrUnknownDriverType) {
		t.Errorf("an unknown driver type = %v", err)
	}
}

// fakeStore is a host credential store held in memory. It keeps what it
// handed out, so a test can see whether that was wiped.
type fakeStore struct {
	values map[string]string
	issued []*MemorySecret
}

var errNoEntry = errors.New("no such entry")

func (s *fakeStore) LookupSecret(_ context.Context, name string) (Secret, error) {
	value, ok := s.values[name]
	if !ok {
		return nil, errNoEntry
	}
	secret := NewMemorySecret([]byte(value))
	s.issued = append(s.issued, secret)
	return secret, nil
}

func TestAHostStoreSuppliesAMountsSecrets(t *testing.T) {
	store := &fakeStore{values: map[string]string{"work/id": "placeholder-id", "work/key": "placeholder-key"}}
	secrets, err := LoadSecrets(context.Background(), store, map[string]string{
		"access_key_id": "work/id", "secret_access_key": "work/key",
	})
	if err != nil {
		t.Fatalf("LoadSecrets: %v", err)
	}
	d := &secretDriver{}
	if err := MountWithSecrets(context.Background(), d, nil, secrets); err != nil {
		t.Fatalf("MountWithSecrets: %v", err)
	}
	if d.seen["access_key_id"] != "placeholder-id" || d.seen["secret_access_key"] != "placeholder-key" {
		t.Error("the driver did not get the store's secrets under its config keys")
	}
	secrets.Zero()
	for i, s := range store.issued {
		if s.Reveal() != "" {
			t.Errorf("secret %d was not wiped", i)
		}
	}
}

func TestAFailedLookupWipesWhatWasLoaded(t *testing.T) {
	store := &fakeStore{values: map[string]string{"a": "placeholder", "b": "placeholder"}}
	secrets, err := LoadSecrets(context.Background(), store, map[string]string{"k1": "a", "k2": "b", "k3": "missing"})
	if !errors.Is(err, errNoEntry) || secrets != nil {
		t.Fatalf("LoadSecrets = %v secrets, %v; want none and the store's error", len(secrets), err)
	}
	for i, s := range store.issued {
		if s.Reveal() != "" {
			t.Errorf("secret %d outlived the failed load", i)
		}
	}
}
