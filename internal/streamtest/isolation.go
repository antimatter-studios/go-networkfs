package streamtest

import (
	"context"
	"strings"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// IsolationDriver mounts without a server and answers Stat with a marker, so
// a test can see which mount ID an export routed to.
type IsolationDriver struct {
	api.Driver
}

func (*IsolationDriver) Mount(context.Context, map[string]string) error { return nil }
func (*IsolationDriver) Unmount(context.Context) error                  { return nil }

func (*IsolationDriver) Stat(context.Context, string) (api.FileInfo, error) {
	return api.FileInfo{Name: "routed", IsDir: true}, nil
}

func (*IsolationDriver) ListDir(context.Context, string) ([]api.FileInfo, error) {
	return nil, nil
}

// MountIDsAreIsolated checks a per-driver archive that holds one connection:
// one mount ID is live at a time, a second ID is refused with a clear error
// instead of replacing the first, calls route only by the live ID, and after
// unmounting the first a second ID can mount.
func MountIDsAreIsolated[I ~int32, E any, S ~uint64, R ~int32](
	t *testing.T, config, path *E,
	mount func(I, *E) R, unmount func(I) R,
	stat func(I, *E, **E) R,
	mountSecrets func(I, *E, **E, **E, S, **E) R,
	fromC func(*E) string, free func(*E),
) {
	t.Helper()
	one, two := I(1), I(2)

	if rc := mount(one, config); rc != 0 {
		t.Fatalf("mount ID 1 = %d, want 0", rc)
	}
	if rc := mount(one, config); rc != 0 {
		t.Errorf("remounting ID 1 = %d, want 0", rc)
	}
	if rc := mount(two, config); rc != -2 {
		t.Errorf("mounting ID 2 while ID 1 is live = %d, want -2 (mount ID in use)", rc)
	}

	var message *E
	if rc := mountSecrets(two, config, nil, nil, 0, &message); rc != -1 {
		t.Errorf("mount_secrets on ID 2 while ID 1 is live = %d, want -1", rc)
	}
	if message != nil {
		got := fromC(message)
		free(message)
		if !strings.Contains(got, "mount ID") || !strings.Contains(got, "1") || !strings.Contains(got, "2") {
			t.Errorf("mount_secrets refused with %q, want a message naming both mount IDs", got)
		}
	} else {
		t.Error("mount_secrets refused the second ID without a message")
	}

	var out *E
	if rc := stat(one, path, &out); rc != 0 {
		t.Errorf("stat on ID 1 = %d, want 0", rc)
	} else if out == nil || !strings.Contains(fromC(out), "routed") {
		t.Errorf("stat on ID 1 did not reach its driver: %v", out)
	}
	if out != nil {
		free(out)
	}

	out = nil
	if rc := stat(two, path, &out); rc == 0 {
		t.Error("stat on unmounted ID 2 succeeded, routing to ID 1's driver")
	}
	if out != nil {
		free(out)
	}

	if rc := unmount(two); rc != 0 {
		t.Errorf("unmounting an unmounted ID 2 = %d, want 0", rc)
	}
	out = nil
	if rc := stat(one, path, &out); rc != 0 {
		t.Errorf("stat on ID 1 after unmounting ID 2 = %d, want 0", rc)
	}
	if out != nil {
		free(out)
	}

	if rc := unmount(one); rc != 0 {
		t.Fatalf("unmount ID 1 = %d, want 0", rc)
	}
	out = nil
	if rc := stat(one, path, &out); rc == 0 {
		t.Error("stat on ID 1 succeeded after unmounting it")
	}
	if out != nil {
		free(out)
	}
	if rc := mount(two, config); rc != 0 {
		t.Errorf("mount ID 2 after unmounting ID 1 = %d, want 0", rc)
	}
	if rc := unmount(two); rc != 0 {
		t.Errorf("unmount ID 2 = %d, want 0", rc)
	}
}
