package streamtest

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// SecretDriver is a driver that accepts any config, and records it.
type SecretDriver struct {
	api.Driver
	mounts int
	config map[string]string
	refuse error
}

func (d *SecretDriver) Mount(_ context.Context, config map[string]string) error {
	d.mounts++
	d.config = maps.Clone(config)
	return d.refuse
}

func (d *SecretDriver) Unmount(context.Context) error { return nil }

// MountSecrets checks an archive's _mount_secrets export, whose mounts reach
// d: a secret arrives under its config key, the caller's buffers are left
// alone, and no message holds a value.
func MountSecrets[I ~int32, E any, S ~uint64, R ~int32](
	t *testing.T, d *SecretDriver,
	export func(id I, config *E, keys, values **E, count S, outErr **E) R,
	toC func(string) *E, fromC func(*E) string, free func(*E),
) {
	t.Helper()
	const value = "placeholder-value"
	mount := func(config *E, keys, values **E, count S, outErr **E) R {
		return export(I(mountID), config, keys, values, count, outErr)
	}
	c := func(s string) *E {
		p := toC(s)
		t.Cleanup(func() { free(p) })
		return p
	}
	keys, values := []*E{c("pass")}, []*E{c(value)}
	message := func(err *E) string {
		if err == nil {
			return ""
		}
		defer free(err)
		return fromC(err)
	}

	t.Run("a secret reaches the driver", func(t *testing.T) {
		var err *E
		if rc := mount(c(`{"user":"u"}`), &keys[0], &values[0], 1, &err); rc != 0 {
			t.Fatalf("mount_secrets = %d, %q", rc, message(err))
		}
		if err != nil {
			t.Errorf("a mount that worked wrote %q", message(err))
		}
		if d.config["user"] != "u" || d.config["pass"] != value {
			t.Error("the driver was not mounted with the config and its secret")
		}
		if fromC(values[0]) != value || fromC(keys[0]) != "pass" {
			t.Error("the caller's buffers were changed")
		}
	})

	t.Run("no secrets is a plain mount", func(t *testing.T) {
		var err *E
		if rc := mount(c(`{"user":"u"}`), nil, nil, 0, &err); rc != 0 {
			t.Fatalf("mount_secrets = %d, %q", rc, message(err))
		}
	})

	t.Run("a refused mount reports the driver's error", func(t *testing.T) {
		d.refuse = errors.New("the server said no")
		defer func() { d.refuse = nil }()
		var err *E
		if rc := mount(c(`{}`), &keys[0], &values[0], 1, &err); rc <= 0 {
			t.Errorf("mount_secrets = %d, want a mount failure", rc)
		}
		if got := message(err); got != "the server said no" {
			t.Errorf("message = %q", got)
		}
		if rc := mount(c(`{}`), &keys[0], &values[0], 1, nil); rc <= 0 {
			t.Errorf("mount_secrets without an error pointer = %d", rc)
		}
	})

	t.Run("bad arguments never reach the driver", func(t *testing.T) {
		before := d.mounts
		null, empty := []*E{nil}, []*E{c("")}
		twice := []*E{keys[0], keys[0]}
		both := []*E{values[0], values[0]}
		for name, call := range map[string]func(err **E) R{
			"malformed JSON":  func(err **E) R { return mount(c(`{not json`), &keys[0], &values[0], 1, err) },
			"in the config":   func(err **E) R { return mount(c(`{"pass":"other"}`), &keys[0], &values[0], 1, err) },
			"the same twice":  func(err **E) R { return mount(c(`{}`), &twice[0], &both[0], 2, err) },
			"no keys array":   func(err **E) R { return mount(c(`{}`), nil, &values[0], 1, err) },
			"no values array": func(err **E) R { return mount(c(`{}`), &keys[0], nil, 1, err) },
			"a NULL key":      func(err **E) R { return mount(c(`{}`), &null[0], &values[0], 1, err) },
			"a NULL value":    func(err **E) R { return mount(c(`{}`), &keys[0], &null[0], 1, err) },
			"an empty key":    func(err **E) R { return mount(c(`{}`), &empty[0], &values[0], 1, err) },
			"an empty value":  func(err **E) R { return mount(c(`{}`), &keys[0], &empty[0], 1, err) },
			"a huge count":    func(err **E) R { return mount(c(`{}`), &keys[0], &values[0], ^S(0), err) },
		} {
			var err *E
			if rc := call(&err); rc != -1 {
				t.Errorf("%s: mount_secrets = %d, want -1", name, rc)
			}
			if got := message(err); got == "" || strings.Contains(got, value) {
				t.Errorf("%s: message = %q, want one without the value", name, got)
			}
		}
		if d.mounts != before {
			t.Errorf("the driver was mounted %d times", d.mounts-before)
		}
	})
}

// ForDriverType fixes the driver type the unified archive's export takes, so
// that MountSecrets can call it as it does the others.
func ForDriverType[I, D ~int32, E any, S ~uint64, R ~int32](
	driverType int, export func(I, D, *E, **E, **E, S, **E) R,
) func(I, *E, **E, **E, S, **E) R {
	return func(id I, config *E, keys, values **E, count S, outErr **E) R {
		return export(id, D(driverType), config, keys, values, count, outErr)
	}
}

// MountSecretsDeadline checks that a _mount_secrets export ends at deadline_ms
// in its config when its driver's Mount does not answer. d is installed as
// the archive's driver by the caller.
func MountSecretsDeadline[I ~int32, E any, S ~uint64, R ~int32](
	t *testing.T, d *SilentMount,
	export func(id I, config *E, keys, values **E, count S, outErr **E) R,
	toC func(string) *E, free func(*E),
) {
	t.Helper()
	Within(t, "mount_secrets", 1, d.Stop, func() int {
		config := toC(`{"deadline_ms":"100"}`)
		defer free(config)
		var err *E
		rc := int(export(I(mountID), config, nil, nil, 0, &err))
		if err != nil {
			free(err)
		}
		return rc
	})
}
