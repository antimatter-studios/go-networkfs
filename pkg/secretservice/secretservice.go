// Package secretservice keeps credentials in the desktop's Secret Service, the
// freedesktop.org D-Bus API that GNOME Keyring and KWallet provide on Linux.
//
// It needs a session bus and an unlocked default keyring. It never prompts: a
// locked keyring is ErrLocked, and unlocking it is left to the desktop.
package secretservice

import (
	"context"
	"errors"
	"fmt"

	"github.com/godbus/dbus/v5"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

var (
	// ErrNotFound reports that no secret is stored under a name.
	ErrNotFound = errors.New("no such secret")
	// ErrLocked reports a keyring that its user has to unlock first.
	ErrLocked = errors.New("the keyring is locked")
)

const (
	busName      = "org.freedesktop.secrets"
	servicePath  = dbus.ObjectPath("/org/freedesktop/secrets")
	noObject     = dbus.ObjectPath("/")
	serviceIface = "org.freedesktop.Secret.Service."
	itemIface    = "org.freedesktop.Secret.Item."
	lockedError  = "org.freedesktop.Secret.Error.IsLocked"
)

// Store is an api.SecretStore over the Secret Service. It is safe for
// concurrent use.
type Store struct {
	conn    *dbus.Conn
	session dbus.ObjectPath
	service string
}

var _ api.SecretStore = (*Store)(nil)

// wireSecret is the Secret Service's Secret structure.
type wireSecret struct {
	Session     dbus.ObjectPath
	Parameters  []byte
	Value       []byte
	ContentType string
}

// Open connects to the Secret Service on the session bus. service names the
// application, and keeps its secrets apart from those of others. ctx bounds
// the opening alone; the caller closes the store.
//
// Values cross the bus unencrypted, in the API's "plain" mode. The bus is a
// local socket of the same user, who can read an unlocked keyring anyway.
func Open(ctx context.Context, service string) (*Store, error) {
	if service == "" {
		return nil, errors.New("open the Secret Service: no service name")
	}
	// The connection lives as long as its context, so it gets its own, which
	// ctx cancels only until Open returns.
	life, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(ctx, cancel)
	defer stop()

	conn, err := dbus.SessionBusPrivateNoAutoStartup(dbus.WithContext(life))
	if err != nil {
		cancel()
		return nil, fmt.Errorf("connect to the session bus: %w", err)
	}
	s := &Store{conn: conn, service: service}
	if err := s.start(ctx); err != nil {
		_ = conn.Close()
		cancel()
		return nil, err
	}
	return s, nil
}

func (s *Store) start(ctx context.Context) error {
	if err := s.conn.Auth(nil); err != nil {
		return fmt.Errorf("authenticate to the session bus: %w", err)
	}
	if err := s.conn.Hello(); err != nil {
		return fmt.Errorf("greet the session bus: %w", err)
	}
	var output dbus.Variant
	err := s.call(ctx, servicePath, serviceIface+"OpenSession", "plain", dbus.MakeVariant("")).
		Store(&output, &s.session)
	if err != nil {
		return fmt.Errorf("open a Secret Service session: %w", err)
	}
	return nil
}

// Close disconnects from the bus, which also ends the session.
func (s *Store) Close() error { return s.conn.Close() }

// StoreSecret keeps value under name in the default keyring, in place of any
// value already there. value stays the caller's to wipe.
func (s *Store) StoreSecret(ctx context.Context, name string, value []byte) error {
	if name == "" || len(value) == 0 {
		return fmt.Errorf("store a secret: %w: it has no name or no value", api.ErrInvalidSecret)
	}
	secret := wireSecret{Session: s.session, Parameters: []byte{}, Value: value, ContentType: "text/plain"}

	// Another client's item may carry further attributes, which CreateItem would
	// not replace: it would add a second item. So every match is overwritten.
	items, err := s.find(ctx, name)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("store secret %q: %w", name, err)
	}
	for _, item := range items {
		if err := refused(s.call(ctx, item, itemIface+"SetSecret", secret).Err, noObject); err != nil {
			return fmt.Errorf("store secret %q: %w", name, err)
		}
	}
	if len(items) > 0 {
		return nil
	}

	var keyring dbus.ObjectPath
	if err := s.call(ctx, servicePath, serviceIface+"ReadAlias", "default").Store(&keyring); err != nil {
		return fmt.Errorf("find the default keyring: %w", err)
	}
	if keyring == noObject {
		return errors.New("store a secret: there is no default keyring")
	}
	properties := map[string]dbus.Variant{
		itemIface + "Label":      dbus.MakeVariant(s.service + ": " + name),
		itemIface + "Attributes": dbus.MakeVariant(s.attributes(name)),
	}
	var item, prompt dbus.ObjectPath
	err = s.call(ctx, keyring, "org.freedesktop.Secret.Collection.CreateItem", properties, secret, true).
		Store(&item, &prompt)
	if err := refused(err, prompt); err != nil {
		return fmt.Errorf("store secret %q: %w", name, err)
	}
	return nil
}

// LookupSecret implements api.SecretStore. It fails with ErrNotFound for a name
// that has no secret, and with ErrLocked when its keyring is locked.
func (s *Store) LookupSecret(ctx context.Context, name string) (api.Secret, error) {
	items, err := s.find(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("look up secret %q: %w", name, err)
	}
	var secret wireSecret
	err = s.call(ctx, items[0], itemIface+"GetSecret", s.session).Store(&secret)
	if err := refused(err, noObject); err != nil {
		return nil, fmt.Errorf("look up secret %q: %w", name, err)
	}
	return api.NewMemorySecret(secret.Value), nil
}

// DeleteSecret removes the secret stored under name. Its errors are those of
// LookupSecret.
func (s *Store) DeleteSecret(ctx context.Context, name string) error {
	items, err := s.find(ctx, name)
	if err != nil {
		return fmt.Errorf("delete secret %q: %w", name, err)
	}
	for _, item := range items {
		var prompt dbus.ObjectPath
		err := s.call(ctx, item, itemIface+"Delete").Store(&prompt)
		if err := refused(err, prompt); err != nil {
			return fmt.Errorf("delete secret %q: %w", name, err)
		}
	}
	return nil
}

// attributes identify an item. They are the ones secret-tool gives an item for
// "service <service> username <name>", so that either finds the other's.
func (s *Store) attributes(name string) map[string]string {
	return map[string]string{"service": s.service, "username": name}
}

// find returns the unlocked items stored under name, at least one.
func (s *Store) find(ctx context.Context, name string) ([]dbus.ObjectPath, error) {
	var unlocked, locked []dbus.ObjectPath
	err := s.call(ctx, servicePath, serviceIface+"SearchItems", s.attributes(name)).Store(&unlocked, &locked)
	switch {
	case err != nil:
		return nil, err
	case len(locked) > 0:
		return nil, ErrLocked
	case len(unlocked) == 0:
		return nil, ErrNotFound
	}
	return unlocked, nil
}

func (s *Store) call(ctx context.Context, path dbus.ObjectPath, method string, args ...any) *dbus.Call {
	return s.conn.Object(busName, path).CallWithContext(ctx, method, 0, args...)
}

// refused turns the two ways a service says that a keyring is locked, an error
// and a prompt it wants shown, into ErrLocked.
func refused(err error, prompt dbus.ObjectPath) error {
	var failure dbus.Error
	if errors.As(err, &failure) && failure.Name == lockedError {
		return ErrLocked
	}
	if err != nil {
		return err
	}
	if prompt != noObject {
		return ErrLocked
	}
	return nil
}
