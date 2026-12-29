// ftp/pool.go - One mount's FTP connections.

package ftp

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/antimatter-studios/goftp"
)

// defaultPoolSize is the number of connections a mount uses when pool_size
// is absent.
const defaultPoolSize = 5

// defaultKeepaliveInterval is how often idle pooled connections are sent a
// keepalive when keepalive_interval is absent.
const defaultKeepaliveInterval = 30 * time.Second

// Each operation borrows a goftp client exclusively. goftp closes all
// connections in a client at once, so separate clients let us close idle
// sessions without interrupting active transfers.
type pool struct {
	config    goftp.Config
	addr      string
	hosts     []string
	next      atomic.Uint64
	slots     chan struct{}
	size      int
	keepalive time.Duration
	waits     *waits
	closed    chan struct{}
	// noMLSD is set once the server refuses MLSD, so listings use LIST.
	noMLSD atomic.Bool

	mu       sync.Mutex
	idle     []*goftp.Client
	checking map[*goftp.Client]struct{}
}

func newPool(config goftp.Config, addr string, waits *waits, size int, keepalive time.Duration) (*pool, error) {
	hosts, err := resolveHosts(addr)
	if err != nil {
		return nil, err
	}
	p := &pool{
		config:    config,
		addr:      addr,
		hosts:     hosts,
		slots:     make(chan struct{}, size),
		size:      size,
		keepalive: keepalive,
		waits:     waits,
		closed:    make(chan struct{}),
		checking:  make(map[*goftp.Client]struct{}),
	}
	client, err := p.dial()
	if err != nil {
		return nil, err
	}
	p.idle = append(p.idle, client)
	if keepalive > 0 {
		go p.keepaliveLoop(keepalive)
	}
	return p, nil
}

// keepaliveLoop sends one cheap command on each idle connection every
// interval. goftp has no public NOOP, so PWD is the equivalent no-op
// command; a connection that fails it is closed and dropped from the pool.
func (p *pool) keepaliveLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-p.closed:
			return
		case <-p.waits.ended:
			return
		case <-ticker.C:
			for p.keepaliveOne() {
			}
		}
	}
}

// keepaliveOne takes one idle connection, keeps it alive, and reports
// whether another idle connection may be checked in this tick. A keepalive
// holds a slot so it never opens a connection beyond the pool's size.
func (p *pool) keepaliveOne() bool {
	select {
	case p.slots <- struct{}{}:
	case <-p.closed:
		return false
	case <-p.waits.ended:
		return false
	default:
		return false
	}
	p.mu.Lock()
	select {
	case <-p.closed:
		p.mu.Unlock()
		<-p.slots
		return false
	default:
	}
	if len(p.idle) == 0 {
		p.mu.Unlock()
		<-p.slots
		return false
	}
	n := len(p.idle) - 1
	client := p.idle[n]
	p.idle[n] = nil
	p.idle = p.idle[:n]
	p.checking[client] = struct{}{}
	p.mu.Unlock()

	_, err := client.Getwd()

	p.mu.Lock()
	delete(p.checking, client)
	closed := false
	select {
	case <-p.closed:
		closed = true
	default:
	}
	if err == nil && !closed {
		p.idle = append(p.idle, client)
	}
	p.mu.Unlock()
	<-p.slots
	if err != nil || closed {
		_ = client.Close()
	}
	return !closed
}

// Match goftp's IPv4 preference and keep its round-robin choice of resolved
// addresses across the clients in this pool.
func resolveHosts(addr string) ([]string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if net.ParseIP(host) != nil {
		return []string{addr}, nil
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return nil, fmt.Errorf("error resolving host %q: %w", host, err)
	}
	var ipv4, ipv6 []string
	for _, ip := range ips {
		address := net.JoinHostPort(ip.String(), port)
		if ip.To4() != nil {
			ipv4 = append(ipv4, address)
		} else {
			ipv6 = append(ipv6, address)
		}
	}
	if len(ipv4) > 0 {
		return ipv4, nil
	}
	if len(ipv6) > 0 {
		return ipv6, nil
	}
	return nil, errors.New("DNS lookup returned no FTP addresses")
}

func (p *pool) dial() (*goftp.Client, error) {
	start := int((p.next.Add(1) - 1) % uint64(len(p.hosts)))
	hosts := append(append([]string{}, p.hosts[start:]...), p.hosts[:start]...)
	return goftp.DialConfig(p.config, hosts...)
}

// waits calls off every wait for a connection when a mount ends. Each mount
// has its own, which its pools share when a reconnect replaces one with
// another. Once cancelled it stays so: a later mount has new waits.
type waits struct {
	once  sync.Once
	ended chan struct{}
}

func newWaits() *waits { return &waits{ended: make(chan struct{})} }

func (w *waits) cancel() { w.once.Do(func() { close(w.ended) }) }

// do runs op with a client to itself.
func (p *pool) do(op func(*goftp.Client) error) error { return p.doUnless(nil, op) }

// doUnless calls off waits when the upload, mount or pool ends. An operation
// that has taken a client can finish even if the pool closes in the meantime.
func (p *pool) doUnless(cancelled <-chan struct{}, op func(*goftp.Client) error) error {
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-cancelled:
	case <-p.waits.ended:
	case <-p.closed:
	}

	client, err := p.takeIdle(cancelled)
	if err != nil {
		return err
	}
	if client == nil {
		client, err = p.dial()
		if err != nil {
			return err
		}
	}
	defer p.putIdle(client)
	return op(client)
}

// A nil client with no error reserves the slot for a new connection.
func (p *pool) takeIdle(cancelled <-chan struct{}) (*goftp.Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Several select cases may have been ready. Check cancellation even if
	// the caller got a slot.
	select {
	case <-p.waits.ended:
		return nil, errMountEnding
	default:
	}
	select {
	case <-cancelled:
		return nil, errUploadAborted
	default:
	}
	select {
	case <-p.closed:
		return nil, net.ErrClosed
	default:
	}
	if n := len(p.idle); n > 0 {
		client := p.idle[n-1]
		p.idle[n-1] = nil
		p.idle = p.idle[:n-1]
		return client, nil
	}
	return nil, nil
}

func (p *pool) putIdle(client *goftp.Client) {
	p.mu.Lock()
	select {
	case <-p.closed:
		p.mu.Unlock()
		_ = client.Close()
	default:
		p.idle = append(p.idle, client)
		p.mu.Unlock()
	}
}

func (p *pool) Stat(path string) (info os.FileInfo, err error) {
	err = p.do(func(client *goftp.Client) error { info, err = client.Stat(path); return err })
	return info, err
}

func (p *pool) ReadDir(path string) (entries []os.FileInfo, err error) {
	err = p.do(func(client *goftp.Client) error { entries, err = client.ReadDir(path); return err })
	return entries, err
}

func (p *pool) Mkdir(path string) error {
	return p.do(func(client *goftp.Client) error { _, err := client.Mkdir(path); return err })
}

func (p *pool) Delete(path string) error {
	return p.do(func(client *goftp.Client) error { return client.Delete(path) })
}

func (p *pool) Rmdir(path string) error {
	return p.do(func(client *goftp.Client) error { return client.Rmdir(path) })
}

func (p *pool) Rename(from, to string) error {
	return p.do(func(client *goftp.Client) error { return client.Rename(from, to) })
}

func (p *pool) ChecksumAlgorithms() (algos []string, err error) {
	err = p.do(func(client *goftp.Client) error {
		algos, err = client.ChecksumAlgorithms()
		return err
	})
	return algos, err
}

func (p *pool) Checksum(path, algorithm string) (sum string, err error) {
	err = p.do(func(client *goftp.Client) error {
		sum, err = client.Checksum(path, algorithm)
		return err
	})
	return sum, err
}

func (p *pool) Retrieve(path string, dest io.Writer) error {
	return p.do(func(client *goftp.Client) error { return client.Retrieve(path, dest) })
}

// RetrieveRange downloads at most length bytes from offset with REST and RETR.
// It drives the raw connection directly: the client library refuses REST when
// the server supports it but does not advertise REST STREAM in FEAT.
func (p *pool) RetrieveRange(path string, offset, length int64) ([]byte, error) {
	var data []byte
	err := p.do(func(client *goftp.Client) error {
		raw, err := client.OpenRawConn()
		if err != nil {
			return err
		}
		defer raw.Close()
		expect := func(want string, f string, args ...interface{}) error {
			code, msg, err := raw.SendCommand(f, args...)
			if err != nil {
				return err
			}
			ok := code/100 == 2
			if want == "1" {
				ok = code/100 == 1
			} else if want == "3" {
				ok = code/100 == 3
			}
			if !ok {
				return &api.DriverError{Code: 12, Message: fmt.Sprintf("ftp %s: %d %s", fmt.Sprintf(f, args...), code, msg)}
			}
			return nil
		}
		if err := expect("2", "TYPE %s", "I"); err != nil {
			return err
		}
		getter, err := raw.PrepareDataConn()
		if err != nil {
			return err
		}
		if offset > 0 {
			if err := expect("3", "REST %d", offset); err != nil {
				return err
			}
		}
		if err := expect("1", "RETR %s", path); err != nil {
			return err
		}
		dc, err := getter()
		if err != nil {
			return err
		}
		data, err = io.ReadAll(io.LimitReader(dc, length))
		dc.Close()
		// A full range closes the data connection before the server has
		// sent the rest of the file, so its closing reply may report the
		// aborted transfer (426 or 551). The requested bytes arrived,
		// and raw.Close ends this control connection anyway.
		if err != nil || int64(len(data)) == length {
			return err
		}
		code, msg, restErr := raw.ReadResponse()
		if err == nil && restErr != nil {
			err = restErr
		}
		if err == nil && code/100 != 2 {
			err = &api.DriverError{Code: 12, Message: fmt.Sprintf("ftp RETR: %d %s", code, msg)}
		}
		return err
	})
	return data, err
}

// Store uploads src, unless cancelled is closed while the upload still waits
// for a connection: the server then never hears of it.
func (p *pool) Store(path string, src io.Reader, cancelled <-chan struct{}) error {
	return p.doUnless(cancelled, func(client *goftp.Client) error { return client.Store(path, src) })
}

// StoreConfined resolves path on the same borrowed connection the upload will
// use, so a full pool does not add another wait before the upload waits.
func (p *pool) StoreConfined(rootPath, requested string, src io.Reader, cancelled <-chan struct{}) error {
	return p.doUnless(cancelled, func(client *goftp.Client) error {
		resolved, err := resolveFTPPathWith(client.ReadDir, rootPath, requested, true)
		if err != nil {
			return err
		}
		return client.Store(resolved, src)
	})
}

// isClosed reports whether the pool has been closed, by a reconnect or by the
// mount's end.
func (p *pool) isClosed() bool {
	select {
	case <-p.closed:
		return true
	default:
		return false
	}
}

// Close closes idle clients now and lets each borrower close its own client.
func (p *pool) Close() error {
	p.mu.Lock()
	select {
	case <-p.closed:
		p.mu.Unlock()
		return nil
	default:
		close(p.closed)
	}
	idle := p.idle
	p.idle = nil
	for client := range p.checking {
		idle = append(idle, client)
	}
	p.checking = make(map[*goftp.Client]struct{})
	p.mu.Unlock()
	for _, client := range idle {
		_ = client.Close()
	}
	return nil
}
