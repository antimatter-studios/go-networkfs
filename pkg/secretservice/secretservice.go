// Package secretservice keeps credentials in the desktop's Secret Service, the
// freedesktop.org D-Bus API that GNOME Keyring and KWallet provide on Linux.
package secretservice

import (
	"context"
	"errors"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

var (
	// ErrNotFound reports that no secret is stored under a name.
	ErrNotFound = errors.New("no such secret")
	// ErrLocked reports a keyring that its user has to unlock first.
	ErrLocked = errors.New("the keyring is locked")

	errNotImplemented = errors.New("no Secret Service backend is implemented")
)

// Store is an api.SecretStore over the Secret Service.
type Store struct{}

var _ api.SecretStore = (*Store)(nil)

// Open connects to the Secret Service on the session bus.
func Open(context.Context, string) (*Store, error) { return nil, errNotImplemented }

// Close disconnects from the bus.
func (s *Store) Close() error { return errNotImplemented }

// StoreSecret keeps value under name.
func (s *Store) StoreSecret(context.Context, string, []byte) error { return errNotImplemented }

// LookupSecret implements api.SecretStore.
func (s *Store) LookupSecret(context.Context, string) (api.Secret, error) {
	return nil, errNotImplemented
}

// DeleteSecret removes the secret stored under name.
func (s *Store) DeleteSecret(context.Context, string) error { return errNotImplemented }
