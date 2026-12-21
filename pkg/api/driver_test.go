package api

import (
	"context"
	"errors"
	"io"
	"reflect"
	"testing"
)

// fakeDriver is a minimal Driver used to exercise the registry and
// MountManager without touching any real network code.
type fakeDriver struct {
	mounted    bool
	unmounted  bool
	lastConfig map[string]string
	mountErr   error
	unmountErr error
}

func (f *fakeDriver) Name() string { return "fake" }
func (f *fakeDriver) Mount(_ context.Context, c map[string]string) error {
	f.mounted = true
	f.lastConfig = c
	return f.mountErr
}
func (f *fakeDriver) Unmount(_ context.Context) error {
	f.unmounted = true
	return f.unmountErr
}
func (f *fakeDriver) Stat(context.Context, string) (FileInfo, error)      { return FileInfo{}, nil }
func (f *fakeDriver) ListDir(context.Context, string) ([]FileInfo, error) { return nil, nil }
func (f *fakeDriver) OpenFile(context.Context, string) (io.ReadCloser, error) {
	return nil, nil
}
func (f *fakeDriver) CreateFile(context.Context, string) (io.WriteCloser, error) {
	return nil, nil
}
func (f *fakeDriver) Mkdir(context.Context, string) error          { return nil }
func (f *fakeDriver) Remove(context.Context, string) error         { return nil }
func (f *fakeDriver) Rename(context.Context, string, string) error { return nil }

// resetRegistry restores the registry after a test mutates it, so we
// don't pollute global state for other tests in the package.
func resetRegistry(t *testing.T) {
	t.Helper()
	saved := make(map[int]DriverFactory, len(registry))
	for k, v := range registry {
		saved[k] = v
	}
	t.Cleanup(func() { registry = saved })
}

func TestRegisterAndGetDriver(t *testing.T) {
	resetRegistry(t)
	registry = make(map[int]DriverFactory)

	calls := 0
	RegisterDriver(42, func() Driver {
		calls++
		return &fakeDriver{}
	})

	d, ok := GetDriver(42)
	if !ok {
		t.Fatal("expected driver 42 to be registered")
	}
	if d == nil {
		t.Fatal("expected non-nil driver")
	}
	if calls != 1 {
		t.Fatalf("factory called %d times, want 1", calls)
	}

	// Factory should run fresh on each GetDriver call so mounts don't
	// share state via accident.
	_, _ = GetDriver(42)
	if calls != 2 {
		t.Fatalf("factory called %d times, want 2 after second GetDriver", calls)
	}
}

func TestGetDriverUnknown(t *testing.T) {
	resetRegistry(t)
	registry = make(map[int]DriverFactory)

	if d, ok := GetDriver(999); ok || d != nil {
		t.Fatalf("expected (nil,false) for unknown driver, got (%v,%v)", d, ok)
	}
}

func TestListDriverTypes(t *testing.T) {
	resetRegistry(t)
	registry = make(map[int]DriverFactory)

	RegisterDriver(1, func() Driver { return &fakeDriver{} })
	RegisterDriver(2, func() Driver { return &fakeDriver{} })
	RegisterDriver(3, func() Driver { return &fakeDriver{} })

	got := ListDriverTypes()
	if len(got) != 3 {
		t.Fatalf("ListDriverTypes len=%d, want 3", len(got))
	}
	seen := map[int]bool{}
	for _, v := range got {
		seen[v] = true
	}
	for _, want := range []int{1, 2, 3} {
		if !seen[want] {
			t.Errorf("missing driver type %d", want)
		}
	}
}

func TestMountManagerMountUnmount(t *testing.T) {
	resetRegistry(t)
	registry = make(map[int]DriverFactory)

	var last *fakeDriver
	RegisterDriver(1, func() Driver {
		last = &fakeDriver{}
		return last
	})

	mm := NewMountManager()
	cfg := map[string]string{"host": "example"}
	if err := mm.Mount(context.Background(), 100, 1, cfg); err != nil {
		t.Fatalf("Mount: %v", err)
	}
	if !last.mounted || last.lastConfig["host"] != "example" {
		t.Fatalf("driver not called correctly: %+v", last)
	}

	d, ok := mm.Get(100)
	if !ok || d != last {
		t.Fatal("Get(100) did not return mounted driver")
	}

	if err := mm.Unmount(context.Background(), 100); err != nil {
		t.Fatalf("Unmount: %v", err)
	}
	if !last.unmounted {
		t.Fatal("Unmount did not call driver.Unmount")
	}

	if _, ok := mm.Get(100); ok {
		t.Fatal("Get should return false after Unmount")
	}
}

func TestMountManagerUnknownDriver(t *testing.T) {
	resetRegistry(t)
	registry = make(map[int]DriverFactory)

	mm := NewMountManager()
	err := mm.Mount(context.Background(), 1, 999, nil)
	if !errors.Is(err, ErrUnknownDriverType) && err != ErrUnknownDriverType {
		t.Fatalf("expected ErrUnknownDriverType, got %v", err)
	}
}

func TestMountManagerMountError(t *testing.T) {
	resetRegistry(t)
	registry = make(map[int]DriverFactory)

	want := errors.New("boom")
	RegisterDriver(1, func() Driver { return &fakeDriver{mountErr: want} })

	mm := NewMountManager()
	if err := mm.Mount(context.Background(), 1, 1, nil); err != want {
		t.Fatalf("expected %v, got %v", want, err)
	}
	if _, ok := mm.Get(1); ok {
		t.Fatal("failed mount should not populate MountManager")
	}
}

func TestMountManagerUnmountNotFound(t *testing.T) {
	mm := NewMountManager()
	if err := mm.Unmount(context.Background(), 42); err != ErrMountNotFound {
		t.Fatalf("expected ErrMountNotFound, got %v", err)
	}
}

func TestDriverErrorError(t *testing.T) {
	e := &DriverError{Code: 7, Message: "nope"}
	if e.Error() != "nope" {
		t.Fatalf("Error() = %q, want %q", e.Error(), "nope")
	}
}

func TestSentinelErrors(t *testing.T) {
	// Sanity-check that the sentinel errors all have non-empty messages
	// and distinct codes.
	errs := []*DriverError{
		ErrUnknownDriverType, ErrMountNotFound, ErrNotConnected,
		ErrPermissionDenied, ErrNotFound, ErrExists,
	}
	codes := map[int]bool{}
	for _, e := range errs {
		if e.Message == "" {
			t.Errorf("sentinel with code %d has empty message", e.Code)
		}
		if codes[e.Code] {
			t.Errorf("duplicate sentinel code %d", e.Code)
		}
		codes[e.Code] = true
	}
}

// Driver methods take no mount ID: the MountManager owns the ID-to-driver
// table and each driver instance serves one mount.
func TestDriverInterfaceHasNoMountIDParameter(t *testing.T) {
	check := func(name string, typ reflect.Type) {
		t.Helper()
		for i := 0; i < typ.NumMethod(); i++ {
			method := typ.Method(i)
			mt := method.Type
			// For an interface type, Method.Type is the method signature
			// without a receiver.
			params := make([]reflect.Type, 0, mt.NumIn())
			for j := 0; j < mt.NumIn(); j++ {
				params = append(params, mt.In(j))
			}
			if len(params) == 0 {
				continue
			}
			// After context.Context (when the method has one), the first
			// parameter must be the path or the next real argument, never an
			// int mount ID.
			first := 0
			if params[0].Implements(reflect.TypeOf((*interface{ Done() <-chan struct{} })(nil)).Elem()) {
				first = 1
			}
			if first >= len(params) {
				continue
			}
			if params[first].Kind() == reflect.Int {
				t.Errorf("%s.%s still takes an int mountID as parameter %d", name, method.Name, first+1)
			}
		}
	}
	check("Driver", reflect.TypeOf((*Driver)(nil)).Elem())
	check("Thumbnailer", reflect.TypeOf((*Thumbnailer)(nil)).Elem())
	check("ConditionalDriver", reflect.TypeOf((*ConditionalDriver)(nil)).Elem())
	check("DirStreamer", reflect.TypeOf((*DirStreamer)(nil)).Elem())
}
