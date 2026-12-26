package streamtest

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

const outageTimeout = 20 * time.Second

// What an outageRelay does with a new connection.
const (
	forwarding = iota // join it to the server
	refusing          // close it at once
	holding           // keep it unanswered until the relay forwards again
)

// outageRelay stands between a driver and its server, so that a test can take
// the server away and give it back at the same address.
type outageRelay struct {
	backend string
	lis     net.Listener

	mu      sync.Mutex
	changed *sync.Cond
	mode    int
	ended   bool
	conns   map[net.Conn]struct{}
	// refused and held count the connections made in those modes, and served
	// those being forwarded now.
	refused, held, served int
	accepted              int
}

func startOutageRelay(t *testing.T, backend string) *outageRelay {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &outageRelay{backend: backend, lis: lis, conns: map[net.Conn]struct{}{}}
	r.changed = sync.NewCond(&r.mu)
	var accepting sync.WaitGroup
	accepting.Go(func() {
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			accepting.Go(func() { r.serve(conn) })
		}
	})
	t.Cleanup(func() {
		_ = lis.Close()
		r.mu.Lock()
		r.ended = true
		r.dropLocked()
		r.changed.Broadcast()
		r.mu.Unlock()
		accepting.Wait()
	})
	return r
}

func (r *outageRelay) serve(client net.Conn) {
	defer client.Close()
	r.mu.Lock()
	r.accepted++
	if r.mode == holding {
		r.held++
		r.changed.Broadcast()
		for r.mode == holding && !r.ended {
			r.changed.Wait()
		}
	}
	if r.mode == refusing || r.ended {
		r.refused++
		r.mu.Unlock()
		return
	}
	r.served++
	r.conns[client] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.conns, client)
		r.served--
		r.changed.Broadcast()
		r.mu.Unlock()
	}()

	server, err := net.DialTimeout("tcp", r.backend, 5*time.Second)
	if err != nil {
		return
	}
	defer server.Close()
	var copying sync.WaitGroup
	copying.Go(func() {
		_, _ = io.Copy(server, client)
		_ = server.Close()
		_ = client.Close()
	})
	_, _ = io.Copy(client, server)
	_ = server.Close()
	_ = client.Close()
	copying.Wait()
}

func (r *outageRelay) dropLocked() {
	for conn := range r.conns {
		_ = conn.Close()
	}
}

// set changes the mode. Anything but forwarding also drops every connection.
func (r *outageRelay) set(mode int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mode = mode
	if mode != forwarding {
		r.dropLocked()
	}
	r.changed.Broadcast()
}

func (r *outageRelay) counts() (accepted, refused, held, served int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.accepted, r.refused, r.held, r.served
}

func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(outageTimeout)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// outageCall is one operation, made on a mount that has a file at path.
type outageCall struct {
	name string
	call func(ctx context.Context, d api.Driver, path string) error
}

const outageBody = "still here"

func outageCalls() []outageCall {
	return []outageCall{
		{"ListDir", func(ctx context.Context, d api.Driver, _ string) error {
			_, err := d.ListDir(ctx, "/")
			return err
		}},
		{"ListDirFunc", func(ctx context.Context, d api.Driver, _ string) error {
			return d.(api.DirStreamer).ListDirFunc(ctx, "/", func(api.FileInfo) error { return nil })
		}},
		{"Stat", func(ctx context.Context, d api.Driver, path string) error {
			_, err := d.Stat(ctx, path)
			return err
		}},
		{"OpenFile", func(ctx context.Context, d api.Driver, path string) error {
			f, err := d.OpenFile(ctx, path)
			if err != nil {
				return err
			}
			got, err := io.ReadAll(f)
			if err == nil && string(got) != outageBody {
				err = errors.New("read " + string(got))
			}
			return errors.Join(err, f.Close())
		}},
		{"ReadAt", func(ctx context.Context, d api.Driver, path string) error {
			got, err := d.(api.RangeReader).ReadAt(ctx, path, 6, 4)
			if err == nil && string(got) != outageBody[6:] {
				err = errors.New("read " + string(got))
			}
			return err
		}},
		{"CreateFile", writeOutageFile},
	}
}

func writeOutageFile(ctx context.Context, d api.Driver, path string) error {
	f, err := d.CreateFile(ctx, path)
	if err != nil {
		return err
	}
	_, err = io.WriteString(f, outageBody)
	return errors.Join(err, f.Close())
}

// lostMount mounts driver through a relay, drops its connection and has one
// operation fail to make it again.
func lostMount(t *testing.T, driver api.Driver, config map[string]string) (*outageRelay, string) {
	t.Helper()
	ctx := context.Background()
	relay := startOutageRelay(t, net.JoinHostPort(config["host"], config["port"]))
	through := maps.Clone(config)
	var err error
	if through["host"], through["port"], err = net.SplitHostPort(relay.lis.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if err := driver.Mount(ctx, through); err != nil {
		t.Fatal(err)
	}
	path := "/outage-" + time.Now().Format("150405.000000000")
	t.Cleanup(func() {
		relay.set(forwarding)
		_ = driver.Unmount(ctx)
		// A mount of its own removes the file, whatever became of this one.
		if err := driver.Mount(ctx, config); err != nil {
			t.Errorf("mounting to clean up: %v", err)
			return
		}
		if err := driver.Remove(ctx, path); err != nil {
			t.Errorf("removing the test's file: %v", err)
		}
		_ = driver.Unmount(ctx)
	})
	if err := writeOutageFile(ctx, driver, path); err != nil {
		t.Fatalf("before the outage: %v", err)
	}

	relay.set(refusing)
	if _, err := driver.ListDir(ctx, "/"); err == nil {
		t.Fatal("a listing succeeded without a server")
	}
	if _, refused, _, _ := relay.counts(); refused == 0 {
		t.Fatal("the failed listing did not try to connect again")
	}
	return relay, path
}

// Outage checks that a mount outlives a reconnect that failed: the next
// operation after the server answers again succeeds, whichever it is. It also
// checks that a mount which has ended stays so.
func Outage(t *testing.T, newDriver func() api.Driver, config map[string]string) {
	ctx := context.Background()
	for _, c := range outageCalls() {
		t.Run(c.name+" after a failed reconnect", func(t *testing.T) {
			driver := newDriver()
			relay, path := lostMount(t, driver, config)
			relay.set(forwarding)
			if err := c.call(ctx, driver, path); err != nil {
				t.Errorf("with the server back: %v", err)
			}
		})
	}

	t.Run("still down", func(t *testing.T) {
		driver := newDriver()
		relay, path := lostMount(t, driver, config)
		for _, c := range outageCalls() {
			_, before, _, _ := relay.counts()
			err := c.call(ctx, driver, path)
			if err == nil || errors.Is(err, api.ErrNotConnected) {
				t.Errorf("%s on a mount whose server is down: %v, want the connection's error", c.name, err)
			}
			if _, after, _, _ := relay.counts(); after == before {
				t.Errorf("%s did not try to connect", c.name)
			}
		}
	})

	t.Run("unmounted while lost", func(t *testing.T) {
		driver := newDriver()
		relay, path := lostMount(t, driver, config)
		if err := driver.Unmount(ctx); err != nil {
			t.Fatal(err)
		}
		relay.set(forwarding)
		requireEnded(t, driver, relay, path)
	})

	t.Run("unmounted during a reconnect", func(t *testing.T) {
		driver := newDriver()
		relay, path := lostMount(t, driver, config)
		relay.set(holding)
		var racing sync.WaitGroup
		// Whether this listing is answered is a race; what it leaves is not.
		racing.Go(func() { _, _ = driver.ListDir(ctx, "/") })
		eventually(t, "the listing connects again", func() bool {
			_, _, held, _ := relay.counts()
			return held > 0
		})
		racing.Go(func() {
			if err := driver.Unmount(ctx); err != nil {
				t.Errorf("unmount: %v", err)
			}
		})
		// Let the unmount reach the driver before the reconnect can finish.
		time.Sleep(50 * time.Millisecond)
		relay.set(forwarding)
		racing.Wait()
		requireEnded(t, driver, relay, path)
	})
}

// requireEnded checks that an unmounted driver answers ErrNotConnected, makes
// no connection and has none left.
func requireEnded(t *testing.T, driver api.Driver, relay *outageRelay, path string) {
	t.Helper()
	before, _, _, _ := relay.counts()
	for _, c := range outageCalls() {
		if err := c.call(context.Background(), driver, path); !errors.Is(err, api.ErrNotConnected) {
			t.Errorf("%s after unmount: %v, want %v", c.name, err, api.ErrNotConnected)
		}
	}
	eventually(t, "the ended mount's connections are closed", func() bool {
		_, _, _, served := relay.counts()
		return served == 0
	})
	if after, _, _, _ := relay.counts(); after != before {
		t.Errorf("the ended mount made %d connection(s)", after-before)
	}
}
