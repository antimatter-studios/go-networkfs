package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"sync"
)

// ErrInvalidSecret reports a secret a mount cannot use: one that is nil or
// empty, as a wiped one is, one without a config key, or one whose key is
// also in the config.
var ErrInvalidSecret = errors.New("invalid secret")

// ErrShortBuffer reports a destination buffer too small for a revealed
// secret. Nothing is copied in that case.
var ErrShortBuffer = errors.New("secret buffer too small")

// Secret is a credential its holder can wipe. A host implements it over its
// own credential store, or uses MemorySecret.
//
// Wiping has limits. Reveal returns a Go string, which is immutable: neither
// it nor any copy of it can be overwritten, and it lasts until the garbage
// collector reuses its memory. The drivers' protocol libraries take strings
// and keep them for as long as the mount lives, some of them to reconnect. So
// Zero ends the secret's own copy and no other. A Secret may also implement
// BufferRevealer, and callers that want a copy they can wipe themselves can
// use RevealInto with any Secret.
type Secret interface {
	// Reveal returns the credential, or "" once it has been wiped. Call it as
	// late as possible and do not keep the result.
	Reveal() string
	// Zero wipes the credential. It may be called more than once.
	Zero()
}

// BufferRevealer is a Secret that copies its credential into a caller-supplied
// byte slice, so the caller can wipe that copy after use. MemorySecret
// implements it; RevealInto uses it when a Secret does, and otherwise copies
// Reveal's string.
type BufferRevealer interface {
	// RevealInto copies the credential into dst and returns the number of
	// bytes written. It returns ErrShortBuffer, writing nothing, when dst is
	// too small. After Zero it writes nothing and returns 0, nil.
	RevealInto(dst []byte) (int, error)
}

// RevealInto copies secret's credential into dst and returns the number of
// bytes written. It uses the Secret's own RevealInto when it implements
// BufferRevealer, and otherwise copies Reveal's immutable string. It returns
// ErrShortBuffer, writing nothing, when dst is too small, and ErrInvalidSecret
// when secret is nil.
func RevealInto(secret Secret, dst []byte) (int, error) {
	if secret == nil {
		return 0, ErrInvalidSecret
	}
	if revealer, ok := secret.(BufferRevealer); ok {
		return revealer.RevealInto(dst)
	}
	value := secret.Reveal()
	if len(dst) < len(value) {
		return 0, ErrShortBuffer
	}
	return copy(dst, value), nil
}

// Secrets maps a driver's config keys, such as "pass" or "refresh_token", to
// the credentials that belong under them.
type Secrets map[string]Secret

// Zero wipes every secret in s.
func (s Secrets) Zero() {
	for _, secret := range s {
		if secret != nil {
			secret.Zero()
		}
	}
}

// MemorySecret is a Secret held in a byte slice, which Zero overwrites. It is
// safe for concurrent use, and formatting it prints no part of the value.
type MemorySecret struct {
	mu    sync.Mutex
	value []byte
}

// NewMemorySecret returns a secret that takes ownership of value: it is not
// copied, so that Zero wipes the caller's bytes too, and the caller must not
// change it afterwards. A value converted from a string leaves that string
// behind.
func NewMemorySecret(value []byte) *MemorySecret { return &MemorySecret{value: value} }

// Reveal implements Secret.
func (s *MemorySecret) Reveal() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.value)
}

// RevealInto implements BufferRevealer by copying the backing bytes into dst,
// which the caller owns and can wipe. It returns ErrShortBuffer, writing
// nothing, when dst is too small.
func (s *MemorySecret) RevealInto(dst []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(dst) < len(s.value) {
		return 0, ErrShortBuffer
	}
	return copy(dst, s.value), nil
}

// Zero implements Secret by overwriting the backing bytes.
func (s *MemorySecret) Zero() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.value)
	s.value = nil
}

// Format implements fmt.Formatter, so that no verb prints the value.
func (s *MemorySecret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[secret]") }

// SecretStore is what a host's credential store implements to supply mounts:
// a system keychain, a vault, or a map in a test. This package includes no
// platform's store.
type SecretStore interface {
	// LookupSecret returns the secret stored under name. Each call returns a
	// secret of its own, which the caller wipes.
	LookupSecret(ctx context.Context, name string) (Secret, error)
}

// LoadSecrets looks up the secrets of one mount. names maps each config key to
// the name its credential has in store. When a lookup fails, those already
// loaded are wiped. The caller wipes the result once the mount has returned.
func LoadSecrets(ctx context.Context, store SecretStore, names map[string]string) (Secrets, error) {
	secrets := make(Secrets, len(names))
	for key, name := range names {
		secret, err := store.LookupSecret(ctx, name)
		if err != nil {
			secrets.Zero()
			return nil, fmt.Errorf("look up the secret for %q: %w", key, err)
		}
		secrets[key] = secret
	}
	return secrets, nil
}

// WithSecrets calls use with a copy of config that also holds secrets, and
// takes them out of the copy when use returns. use must not keep the map.
// config is not changed, and secrets are not wiped: they stay the caller's.
func WithSecrets(config map[string]string, secrets Secrets, use func(config map[string]string) error) error {
	merged := make(map[string]string, len(config)+len(secrets))
	maps.Copy(merged, config)
	defer clear(merged)
	for key, secret := range secrets {
		if key == "" {
			return fmt.Errorf("%w: it has no config key", ErrInvalidSecret)
		}
		if _, ok := config[key]; ok {
			return fmt.Errorf("%w: %q is also in the config", ErrInvalidSecret, key)
		}
		if secret == nil {
			return fmt.Errorf("%w: %q is nil", ErrInvalidSecret, key)
		}
		value := secret.Reveal()
		if value == "" {
			return fmt.Errorf("%w: %q is empty or was wiped", ErrInvalidSecret, key)
		}
		merged[key] = value
	}
	return use(merged)
}

// MountWithSecrets mounts driver with config and secrets, for any driver. The
// caller may wipe the secrets as soon as it returns.
func MountWithSecrets(ctx context.Context, driver Driver, config map[string]string, secrets Secrets) error {
	return WithSecrets(config, secrets, func(merged map[string]string) error {
		return driver.Mount(ctx, merged)
	})
}

// MountWithSecrets is Mount with credentials supplied apart from config. The
// caller may wipe the secrets as soon as it returns.
func (m *MountManager) MountWithSecrets(ctx context.Context, mountID, driverType int, config map[string]string, secrets Secrets) error {
	return WithSecrets(config, secrets, func(merged map[string]string) error {
		return m.Mount(ctx, mountID, driverType, merged)
	})
}
