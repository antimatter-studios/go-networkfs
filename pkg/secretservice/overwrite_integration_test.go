//go:build linux && secretservice_integration

package secretservice_test

import (
	"crypto/rand"
	"errors"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/secretservice"
)

// Another client's item with one more attribute still matches the name, so a
// store must not leave its old value behind for a lookup to find.
func TestSecretServiceOverwritesAnItemWithMoreAttributes(t *testing.T) {
	ctx, store := openStore(t)
	if _, err := secretTool(t, strings.NewReader(rand.Text()), "store", "--label=test",
		"service", service, "username", "work", "origin", "elsewhere"); err != nil {
		t.Fatalf("secret-tool store: %v", err)
	}
	value := rand.Text()
	if err := store.StoreSecret(ctx, "work", []byte(value)); err != nil {
		t.Fatalf("store: %v", err)
	}
	if got, err := secretTool(t, nil, "lookup", "origin", "elsewhere"); err != nil || got != value {
		t.Errorf("the other client's item keeps its old value (error: %v)", err)
	}
	if err := store.DeleteSecret(ctx, "work"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := store.LookupSecret(ctx, "work"); !errors.Is(err, secretservice.ErrNotFound) {
		t.Errorf("lookup after delete: %v, want ErrNotFound", err)
	}
}
