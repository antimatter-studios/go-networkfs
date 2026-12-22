//go:build linux && secretservice_integration

package secretservice_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/antimatter-studios/go-networkfs/pkg/secretservice"
)

const service = "go-networkfs-test"

// tool finds a program the test needs. Without it the test fails: a skip would
// read like a pass.
func tool(t *testing.T, name, pkg string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("%s is missing, so the real Secret Service cannot be tested: apt-get install %s", name, pkg)
	}
	return path
}

// startDaemon runs cmd until the test ends, and reports its output on failure.
func startDaemon(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", cmd.Path, err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("%s said:\n%s", filepath.Base(cmd.Path), out.String())
		}
	})
}

// startKeyring runs GNOME Keyring on a bus and a home directory of its own, so
// the test never reaches the keyring of whoever runs it.
func startKeyring(t *testing.T) {
	t.Helper()
	bus := tool(t, "dbus-daemon", "dbus")
	send := tool(t, "dbus-send", "dbus")
	installed := tool(t, "gnome-keyring-daemon", "gnome-keyring")

	// Not t.TempDir: a socket's path has room for about 100 characters.
	dir, err := os.MkdirTemp("", "nfs-ss-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	// The package gives the daemon a file capability, to lock its memory, and a
	// container without that capability refuses to run it. A copy has none.
	program, err := os.ReadFile(installed)
	if err != nil {
		t.Fatal(err)
	}
	daemon := filepath.Join(dir, "gnome-keyring-daemon")
	if err := os.WriteFile(daemon, program, 0o700); err != nil {
		t.Fatal(err)
	}

	// No service directories: the bus must not start a second keyring itself.
	address := "unix:path=" + filepath.Join(dir, "bus")
	config := filepath.Join(dir, "bus.conf")
	if err := os.WriteFile(config, []byte(`<busconfig>
  <type>session</type>
  <listen>`+address+`</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>`), 0o600); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"HOME": dir, "XDG_DATA_HOME": dir, "XDG_CONFIG_HOME": dir, "XDG_CACHE_HOME": dir,
		"XDG_RUNTIME_DIR": dir, "DBUS_SESSION_BUS_ADDRESS": address,
	} {
		t.Setenv(key, value)
	}

	startDaemon(t, exec.Command(bus, "--nofork", "--config-file="+config))
	waitFor(t, "the message bus", func() bool {
		_, err := os.Stat(filepath.Join(dir, "bus"))
		return err == nil
	})
	keyring := exec.Command(daemon, "--foreground", "--components=secrets", "--unlock")
	keyring.Stdin = strings.NewReader(rand.Text())
	startDaemon(t, keyring)
	waitFor(t, "gnome-keyring-daemon to answer as org.freedesktop.secrets with its login keyring", func() bool {
		out, err := exec.Command(send, "--session", "--print-reply", "--dest=org.freedesktop.secrets",
			"/org/freedesktop/secrets", "org.freedesktop.Secret.Service.ReadAlias", "string:default").Output()
		return err == nil && strings.Contains(string(out), "/collection/")
	})
}

// patience bounds a wait on a daemon. Creating a keyring syncs it to disk,
// which took 18 s on a machine whose disk was busy and under 1 s otherwise.
const patience = time.Minute

func waitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(patience); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if ready() {
			return
		}
	}
	t.Fatalf("waited %s for %s", patience, what)
}

// secretTool runs libsecret's client, which shares no code with this one.
func secretTool(t *testing.T, stdin io.Reader, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(tool(t, "secret-tool", "libsecret-tools"), args...)
	cmd.Stdin = stdin
	out, err := cmd.Output()
	return string(out), err
}

func openStore(t *testing.T) (context.Context, *secretservice.Store) {
	t.Helper()
	startKeyring(t)
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	t.Cleanup(cancel)
	store, err := secretservice.Open(ctx, service)
	if err != nil {
		t.Fatalf("open the Secret Service: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return ctx, store
}

func TestSecretServiceStoresLooksUpAndWipes(t *testing.T) {
	ctx, store := openStore(t)

	if _, err := store.LookupSecret(ctx, "absent"); !errors.Is(err, secretservice.ErrNotFound) {
		t.Fatalf("lookup of an absent secret: %v, want ErrNotFound", err)
	}

	// The second value replaces the first; another name keeps its own.
	first, second, other := rand.Text(), rand.Text(), rand.Text()
	for _, put := range []struct{ name, value string }{{"work", first}, {"other", other}, {"work", second}} {
		if err := store.StoreSecret(ctx, put.name, []byte(put.value)); err != nil {
			t.Fatalf("store %q: %v", put.name, err)
		}
	}

	secrets, err := api.LoadSecrets(ctx, store, map[string]string{"pass": "work"})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if secrets["pass"].Reveal() != second {
		t.Error("the lookup did not return the value stored last")
	}
	secrets.Zero()
	if secrets["pass"].Reveal() != "" {
		t.Error("the secret survived Zero")
	}

	if got, err := secretTool(t, nil, "lookup", "service", service, "username", "work"); err != nil || got != second {
		t.Errorf("secret-tool does not find the stored value (error: %v)", err)
	}

	if err := store.DeleteSecret(ctx, "work"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := store.LookupSecret(ctx, "work"); !errors.Is(err, secretservice.ErrNotFound) {
		t.Errorf("lookup after delete: %v, want ErrNotFound", err)
	}
	if got, err := secretTool(t, nil, "lookup", "service", service, "username", "work"); err == nil || got != "" {
		t.Error("secret-tool still finds the deleted value")
	}
	if err := store.DeleteSecret(ctx, "work"); !errors.Is(err, secretservice.ErrNotFound) {
		t.Errorf("second delete: %v, want ErrNotFound", err)
	}
	kept, err := store.LookupSecret(ctx, "other")
	if err != nil {
		t.Fatalf("the other secret: %v", err)
	}
	defer kept.Zero()
	if kept.Reveal() != other {
		t.Error("the other secret changed")
	}
}

func TestSecretServiceReadsWhatAnotherClientStored(t *testing.T) {
	ctx, store := openStore(t)
	value := rand.Text()
	if _, err := secretTool(t, strings.NewReader(value), "store", "--label=test", "service", service, "username", "theirs"); err != nil {
		t.Fatalf("secret-tool store: %v", err)
	}
	secret, err := store.LookupSecret(ctx, "theirs")
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	defer secret.Zero()
	if secret.Reveal() != value {
		t.Error("the lookup did not return what secret-tool stored")
	}
}

func TestSecretServiceReportsALockedKeyring(t *testing.T) {
	ctx, store := openStore(t)
	if err := store.StoreSecret(ctx, "work", []byte(rand.Text())); err != nil {
		t.Fatalf("store: %v", err)
	}
	if _, err := secretTool(t, nil, "lock"); err != nil {
		t.Fatalf("secret-tool lock: %v", err)
	}
	if _, err := store.LookupSecret(ctx, "work"); !errors.Is(err, secretservice.ErrLocked) {
		t.Errorf("lookup in a locked keyring: %v, want ErrLocked", err)
	}
	if err := store.StoreSecret(ctx, "new", []byte(rand.Text())); !errors.Is(err, secretservice.ErrLocked) {
		t.Errorf("store in a locked keyring: %v, want ErrLocked", err)
	}
	if err := store.DeleteSecret(ctx, "work"); !errors.Is(err, secretservice.ErrLocked) {
		t.Errorf("delete in a locked keyring: %v, want ErrLocked", err)
	}
}
