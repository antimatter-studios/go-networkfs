package streamtest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// observed is one callback of an Observer.
type observed struct {
	end      bool
	op, path string
	err      error
	duration time.Duration
}

// observations records every callback of one Observer.
type observations struct {
	mu     sync.Mutex
	events []observed
}

func (o *observations) OpStart(op, path string) { o.add(observed{op: op, path: path}) }

func (o *observations) OpEnd(op, path string, err error, duration time.Duration) {
	o.add(observed{end: true, op: op, path: path, err: err, duration: duration})
}

func (o *observations) add(event observed) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, event)
}

// since returns the callbacks after the first n.
func (o *observations) since(n int) []observed {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.events[n:])
}

func (o *observations) count() int { return len(o.since(0)) }

// operations calls a driver's methods, and checks what each one is observed as.
type operations struct {
	t      *testing.T
	seen   *observations
	called map[string]bool
}

// call runs fn, which calls method, and requires that it is observed as one
// op on path that ended with the error fn returned.
func (o *operations) call(method, op, path string, fn func() error) error {
	o.t.Helper()
	o.called[method] = true
	before, start := o.seen.count(), time.Now()
	err := fn()
	elapsed := time.Since(start)
	events := o.seen.since(before)
	if len(events) != 2 || events[0].end || !events[1].end {
		o.t.Errorf("%s: observed %+v, want one start and then one end", method, events)
		return err
	}
	for _, event := range events {
		if event.op != op || event.path != path {
			o.t.Errorf("%s: observed as %q on %q, want %q on %q", method, event.op, event.path, op, path)
		}
	}
	// Reaching the end of a file is not a failure.
	want := err
	if want == io.EOF {
		want = nil
	}
	if got := events[1].err; fmt.Sprint(got) != fmt.Sprint(want) || !errors.Is(got, want) {
		o.t.Errorf("%s: observed to end with %v, want %v", method, got, want)
	}
	if got := events[1].duration; got < 0 || got > elapsed {
		o.t.Errorf("%s: observed to take %v, but it took %v", method, got, elapsed)
	}
	return err
}

// must is call for an operation the server has to accept.
func (o *operations) must(method, op, path string, fn func() error) {
	o.t.Helper()
	if err := o.call(method, op, path, fn); err != nil {
		o.t.Fatalf("%s: %v", method, err)
	}
}

func (o *operations) read(reader io.ReadCloser, path string) {
	o.t.Helper()
	total := 0
	for buf := make([]byte, 8); ; {
		err := o.call("Read", "read", path, func() error {
			n, err := reader.Read(buf)
			total += n
			return err
		})
		if err == io.EOF {
			break
		}
		if err != nil {
			o.t.Fatalf("Read: %v", err)
		}
	}
	if total == 0 {
		o.t.Error("the file was read as empty, so no read of contents was observed")
	}
	o.must("Close", "close", path, reader.Close)
}

func (o *operations) write(method, op, path string, create func() (io.WriteCloser, error), finish string) {
	o.t.Helper()
	var writer io.WriteCloser
	if err := o.call(method, op, path, func() (err error) { writer, err = create(); return err }); err != nil {
		o.t.Fatalf("%s: %v", method, err)
	}
	o.must("Write", "write", path, func() error { _, err := io.WriteString(writer, "upload"); return err })
	if finish == "abort" {
		// Whether anything reached the server differs, and is reported.
		_ = o.call("Abort", "abort", path, func() error { return api.AbortWrite(writer) })
		return
	}
	_ = o.call("Close", "close", path, writer.Close)
}

// Observer calls everything a driver can do on a mount with an api.Observer,
// and requires that each call is observed once, with the error it returned,
// and that nothing is observed after the mount's end. The server must hold a
// file at file; an operation it refuses is still an operation.
func Observer(t *testing.T, driver api.Driver, config map[string]string, file string) {
	t.Helper()
	seen := &observations{}
	o := &operations{t: t, seen: seen, called: map[string]bool{}}
	background := context.Background()
	ctx := api.WithObserver(background, seen)

	if err := o.call("Mount", "mount", "", func() error { return driver.Mount(ctx, nil) }); err == nil {
		t.Fatal("a mount without a config succeeded")
	}
	o.must("Mount", "mount", "", func() error { return driver.Mount(ctx, config) })
	t.Cleanup(func() { _ = driver.Unmount(background) })

	_ = o.call("Stat", "stat", file, func() error { _, err := driver.Stat(background, file); return err })
	cancelled, cancel := context.WithCancel(background)
	cancel()
	if err := o.call("Stat", "stat", file, func() error { _, err := driver.Stat(cancelled, file); return err }); !errors.Is(err, context.Canceled) {
		t.Errorf("Stat with a cancelled context: %v", err)
	}
	o.must("ListDir", "list_dir", "/", func() error { _, err := driver.ListDir(background, "/"); return err })
	o.must("ListDirFunc", "list_dir", "/", func() error {
		return driver.(api.DirStreamer).ListDirFunc(background, "/", func(api.FileInfo) error { return nil })
	})
	_ = o.call("ReadAt", "read_at", file, func() error {
		_, err := driver.(api.RangeReader).ReadAt(background, file, 0, 4)
		return err
	})

	var reader io.ReadCloser
	o.must("OpenFile", "open_file", file, func() (err error) { reader, err = driver.OpenFile(background, file); return err })
	o.read(reader, file)

	const upload = "/upload.txt"
	create := func() (io.WriteCloser, error) { return driver.CreateFile(background, upload) }
	o.write("CreateFile", "create_file", upload, create, "close")
	o.write("CreateFile", "create_file", upload, create, "abort")
	o.capabilities(driver, file)

	_ = o.call("Mkdir", "mkdir", "/directory", func() error { return driver.Mkdir(background, "/directory") })
	_ = o.call("Rename", "rename", upload, func() error { return driver.Rename(background, upload, "/renamed.txt") })
	_ = o.call("Remove", "remove", "/renamed.txt", func() error { return driver.Remove(background, "/renamed.txt") })
	_ = o.call("Remove", "remove", "/directory", func() error { return driver.Remove(background, "/directory") })

	// A file held open past the mount's end is no longer observed.
	o.must("OpenFile", "open_file", file, func() (err error) { reader, err = driver.OpenFile(background, file); return err })
	o.must("Unmount", "unmount", "", func() error { return driver.Unmount(background) })
	ended := seen.count()
	_, _ = reader.Read(make([]byte, 1))
	_ = reader.Close()
	_, _ = driver.Stat(background, file)
	_ = driver.Unmount(background)
	if late := seen.since(ended); len(late) != 0 {
		t.Errorf("observed after the unmount: %+v", late)
	}

	// Nor is anything on a mount that replaced the observed one.
	if err := driver.Mount(ctx, config); err != nil {
		t.Fatal(err)
	}
	if err := driver.Mount(background, config); err != nil {
		t.Fatal(err)
	}
	ended = seen.count()
	if _, err := driver.ListDir(background, "/"); err != nil {
		t.Fatal(err)
	}
	if late := seen.since(ended); len(late) != 0 {
		t.Errorf("observed on a mount without an observer: %+v", late)
	}
	o.complete(driver)
}

// capabilities calls the optional operations the driver has.
func (o *operations) capabilities(driver api.Driver, file string) {
	o.t.Helper()
	ctx := context.Background()
	if d, ok := driver.(api.Checksumer); ok {
		_ = o.call("Checksum", "checksum", file, func() error { _, err := d.Checksum(ctx, file, "md5"); return err })
	}
	if d, ok := driver.(api.Thumbnailer); ok {
		_ = o.call("GetThumbnail", "get_thumbnail", file, func() error { _, err := d.GetThumbnail(ctx, file, 64); return err })
	}
	if d, ok := driver.(api.Symlinker); ok {
		_ = o.call("Symlink", "symlink", "/link", func() error { return d.Symlink(ctx, "file.txt", "/link") })
	}
	if d, ok := driver.(api.Readlinker); ok {
		_ = o.call("Readlink", "readlink", "/link", func() error { _, err := d.Readlink(ctx, "/link"); return err })
	}
	if d, ok := driver.(api.StatFSer); ok {
		_ = o.call("StatFS", "statfs", "/", func() error { _, err := d.StatFS(ctx, "/"); return err })
	}
	if d, ok := driver.(api.RefreshTokenProvider); ok {
		_ = o.call("RefreshToken", "refresh_token", "", func() error { _ = d.RefreshToken(); return nil })
	}
	if d, ok := driver.(api.RenameOverer); ok {
		_ = o.call("RenameOver", "rename_over", "/absent.txt", func() error { return d.RenameOver(ctx, "/absent.txt", "/other.txt") })
	}
	if d, ok := driver.(api.ConditionalDriver); ok {
		create := func() (io.WriteCloser, error) { return d.CreateFileIfMatch("/upload.txt", `"tag"`) }
		o.write("CreateFileIfMatch", "create_file_if_match", "/upload.txt", create, "close")
		_ = o.call("RenameIfMatch", "rename_if_match", file, func() error { return d.RenameIfMatch(file, "/other.txt", `"tag"`, "") })
		_ = o.call("RemoveIfMatch", "remove_if_match", file, func() error { return d.RemoveIfMatch(file, `"tag"`) })
	}
}

// complete requires that every exported method of the driver was called. One
// that is no operation on the server is named here.
func (o *operations) complete(driver api.Driver) {
	o.t.Helper()
	local := []string{"Name", "Stats", "CheckConfig", "CancelWaits"}
	for method := range reflect.TypeOf(driver).Methods() {
		if !o.called[method.Name] && !slices.Contains(local, method.Name) {
			o.t.Errorf("%s is not checked to be observed", method.Name)
		}
	}
}

// HTTPObserver is Observer for an HTTP driver, and checks that an operation
// still running when its mount is unmounted is ended before the unmount is.
func HTTPObserver(t *testing.T, s HTTPServer) {
	t.Run("operations", func(t *testing.T) {
		server := s.start(t)
		close(server.finish)
		Observer(t, s.Driver(), s.Config(server.URL), "/file.txt")
	})
	t.Run("in flight", func(t *testing.T) {
		server := s.start(t)
		finish := sync.OnceFunc(func() { close(server.finish) })
		defer finish()
		seen, driver := &observations{}, s.Driver()
		if err := driver.Mount(api.WithObserver(context.Background(), seen), s.Config(server.URL)); err != nil {
			t.Fatal(err)
		}
		reader, err := driver.OpenFile(context.Background(), "/file.txt")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = io.Copy(io.Discard, reader)
			_ = reader.Close()
		}()
		// The server holds back the end of the file, so a read comes to wait.
		const held = 100 * time.Millisecond
		time.Sleep(2 * held)
		if err := driver.Unmount(context.Background()); err != nil {
			t.Fatal(err)
		}
		events := seen.since(0)
		if len(events) < 2 {
			t.Fatalf("observed %+v, want the read and the unmount to end", events)
		}
		read, unmount := events[len(events)-2], events[len(events)-1]
		if !read.end || read.op != "read" || !errors.Is(read.err, api.ErrMountEnded) || read.duration < held {
			t.Errorf("the waiting read was observed as %+v, want an end with ErrMountEnded after %v", read, held)
		}
		if !unmount.end || unmount.op != "unmount" || unmount.err != nil {
			t.Errorf("the last callback was %+v, want the end of the unmount", unmount)
		}
		finish()
		<-done
		if late := seen.since(len(events)); len(late) != 0 {
			t.Errorf("observed after the unmount: %+v", late)
		}
	})
}
