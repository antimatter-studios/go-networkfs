package api

import (
	"context"
	"errors"
)

// The declarations the tests compile against. Nothing here works yet.

var errSecretsUnimplemented = errors.New("secrets are not implemented")

// ErrInvalidSecret reports a secret that cannot be used.
var ErrInvalidSecret = errors.New("invalid secret")

// Secret is a credential.
type Secret interface {
	Reveal() string
	Zero()
}

// Secrets maps config keys to credentials.
type Secrets map[string]Secret

// Zero does nothing yet.
func (s Secrets) Zero() {}

// MemorySecret is a Secret held in memory.
type MemorySecret struct{ value []byte }

// NewMemorySecret returns a secret over value.
func NewMemorySecret(value []byte) *MemorySecret { return &MemorySecret{value: value} }

// Reveal returns the value.
func (s *MemorySecret) Reveal() string { return string(s.value) }

// Zero does nothing yet.
func (s *MemorySecret) Zero() {}

// SecretStore is a host's credential store.
type SecretStore interface {
	LookupSecret(ctx context.Context, name string) (Secret, error)
}

// LoadSecrets is not implemented yet.
func LoadSecrets(context.Context, SecretStore, map[string]string) (Secrets, error) {
	return nil, errSecretsUnimplemented
}

// MountWithSecrets is not implemented yet.
func MountWithSecrets(context.Context, Driver, map[string]string, Secrets) error {
	return errSecretsUnimplemented
}

// MountWithSecrets is not implemented yet.
func (m *MountManager) MountWithSecrets(context.Context, int, int, map[string]string, Secrets) error {
	return errSecretsUnimplemented
}
