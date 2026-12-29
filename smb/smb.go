// smb/smb.go - SMB/CIFS filesystem driver
//
// This package implements the api.Driver interface for SMB/CIFS
// network shares. It provides read/write access to remote SMB servers.
//
// Migrated from an earlier Go backend (smb.go).

package smb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/antimatter-studios/go-networkfs/internal/mountslot"
	"github.com/antimatter-studios/go-networkfs/internal/observe"
	"github.com/antimatter-studios/go-networkfs/internal/oplog"
	"github.com/antimatter-studios/go-networkfs/internal/pathconfine"
	"github.com/antimatter-studios/go-networkfs/internal/sentinel"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	smb2 "github.com/antimatter-studios/go-smb2-hirochachacha/v2"
)

// Driver type ID - must match dispatcher registry
const DriverTypeID = 3

const shutdownTimeout = 2 * time.Second

func init() {
	// Register this driver with the global registry
	api.RegisterDriver(DriverTypeID, func() api.Driver {
		return &SMBDriver{}
	})
}

// SMBDriver implements the Driver interface for SMB/CIFS connections
type SMBDriver struct {
	// log is the current mount's (api.WithLogger).
	log atomic.Pointer[oplog.Log]
	// observed is the current mount's observer (api.WithObserver).
	observed observe.Slot
	mounts   mountslot.Slot[*smbMount]
}

type smbMount struct {
	log        *oplog.Log
	mu         sync.Mutex
	host       string
	port       int
	user       string
	pass       string
	share      string
	rootPath   string
	encryption encryptionMode
	conn       net.Conn
	session    *smb2.Session
	shareFS    *smb2.Share
	// Per-mount transport counters fed by api.CountingConn. The
	// host-side IOStatsCollector polls a Snapshot() each tick. The
	// SMB protocol does its own framing on top of TCP — we count
	// every byte that traverses the socket regardless of whether
	// SMB encryption is negotiated, which matches what an external
	// monitor would observe.
	stats *api.MountStats
}

// Name returns the driver identifier
func (d *SMBDriver) Name() string {
	return "smb"
}

// Stats implements api.StatsProvider so the MountManager can hand our
// transport counters back through the C ABI.
func (d *SMBDriver) Stats() *api.MountStats { return d.mounts.Stats() }

// portFrom reads the config's port, or the protocol's own.
func portFrom(config map[string]string) (int, error) {
	if config["port"] == "" {
		return 445, nil
	}
	port, err := strconv.Atoi(config["port"])
	if err != nil {
		return 0, &api.DriverError{Code: 11, Message: "invalid port: " + config["port"]}
	}
	return port, nil
}

// CheckConfig implements api.ConfigChecker.
func (d *SMBDriver) CheckConfig(config map[string]string) error {
	if config["host"] == "" {
		return &api.DriverError{Code: 10, Message: "config missing 'host'"}
	}
	if config["share"] == "" {
		return &api.DriverError{Code: 10, Message: "config missing 'share'"}
	}
	if _, err := portFrom(config); err != nil {
		return err
	}
	_, err := encryptionFrom(config)
	return err
}

// Mount establishes the SMB connection, session and mounts the share.
// Config expects: host, port, user, pass, share, root
func (d *SMBDriver) mount(config map[string]string, log *oplog.Log) error {
	if err := d.CheckConfig(config); err != nil {
		return err
	}
	host := config["host"]

	shareName := config["share"]

	user := config["user"]
	pass := config["pass"]

	rootPath := config["root"]
	if rootPath == "" {
		rootPath = "/"
	}

	port, err := portFrom(config)
	if err != nil {
		return err
	}
	encryption, err := encryptionFrom(config)
	if err != nil {
		return err
	}

	m := &smbMount{
		log:        log,
		host:       host,
		port:       port,
		user:       user,
		pass:       pass,
		rootPath:   rootPath,
		encryption: encryption,
		stats:      &api.MountStats{},
		share:      shareName,
	}
	if err := m.connect(); err != nil {
		return &api.DriverError{Code: 12, Message: "connection failed: " + err.Error()}
	}
	d.mounts.Replace(m, m.stats, m.close, nil)
	d.log.Store(log)
	return nil
}

func (d *smbMount) connect() error {
	addr := net.JoinHostPort(d.host, strconv.Itoa(d.port))

	rawConn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return fmt.Errorf("failed to dial SMB: %w", err)
	}
	// Wrap before handing the conn to go-smb2 so every byte the SMB
	// stack reads/writes is counted. SMB2/3 may negotiate session
	// encryption later — we still count the encrypted bytes that
	// actually go on the wire.
	conn := api.WrapConn(rawConn, d.stats)
	smbConn := conn
	var wire *encryptionObserver
	if d.encryption == encryptionRequired {
		wire = &encryptionObserver{Conn: conn}
		smbConn = wire
	}

	dialer := &smb2.Dialer{
		Initiator: &smb2.NTLMInitiator{
			User:     d.user,
			Password: d.pass,
		},
	}

	// DialConn takes the server name separately from the connection: it
	// becomes the host in the UNC paths this session builds, and some servers
	// answer differently depending on the name they were addressed by. The
	// port does not belong in one, so d.host goes in rather than addr.
	session, err := dialer.DialConn(context.Background(), smbConn, d.host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("SMB dial failed: %w", err)
	}

	share, err := session.Mount(d.share)
	if err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		session.WithContext(ctx).Logoff()
		return fmt.Errorf("SMB mount failed: %w", err)
	}

	if wire != nil {
		if !wire.encrypted() {
			// Share-level encryption is only known client-side after tree
			// connect, so one request on the share shows it on the wire.
			_, _ = share.Stat(".")
		}
		if !wire.encrypted() {
			ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
			deadline, _ := ctx.Deadline()
			_ = conn.SetDeadline(deadline)
			_ = share.WithContext(ctx).Umount()
			session.WithContext(ctx).Logoff()
			cancel()
			return fmt.Errorf("SMB encryption required but the server did not negotiate encryption")
		}
	}

	d.conn = conn
	d.session = session
	d.shareFS = share
	return nil
}

// Unmount tears down share then session then connection.
func (d *SMBDriver) unmount() error {
	return d.mounts.Clear()
}

func (d *smbMount) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if d.conn != nil {
		// Bound a blocked socket write as well as waiting for a reply.
		deadline, _ := ctx.Deadline()
		_ = d.conn.SetDeadline(deadline)
	}
	if d.shareFS != nil {
		d.shareFS.WithContext(ctx).Umount()
		d.shareFS = nil
	}
	if d.session != nil {
		// Logoff closes the transport even when the context has expired.
		d.session.WithContext(ctx).Logoff()
		d.session = nil
	}
	d.conn = nil
	return nil
}

// isConnError checks if err looks like a transient connection failure.
func isConnError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "use of closed network connection") ||
		strings.Contains(msg, "EOF") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "session expired")
}

// mapError makes the library's error for a missing path match
// api.ErrNotFound. The library reports os.ErrNotExist only when the server
// answered that the name or the path to it does not exist.
func mapError(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return sentinel.Wrap(err, api.ErrNotFound)
	}
	return err
}

// withReconnect retries an operation on this mount, even if a remount has
// already published another one. Only the goroutine that sees the failed
// connection still installed needs to reconnect.
//
// A nil shareFS is a connection lost to a reconnect that failed, so the
// operation begins by connecting. It never means unmounted: an ended mount is
// out of the slot, and the operations still holding it close it when they end.
func (d *smbMount) withReconnect(name string, op func(*smb2.Share) error) error {
	d.mu.Lock()
	current := d.shareFS
	d.mu.Unlock()
	cause := net.ErrClosed // lost before this operation began
	if current != nil {
		if cause = op(current); !isConnError(cause) {
			return mapError(cause)
		}
	}

	d.mu.Lock()
	if d.shareFS == current || d.shareFS == nil {
		_ = d.close()
		if retryErr := d.log.Reconnect(name, cause, d.connect); retryErr != nil {
			d.mu.Unlock()
			return retryErr
		}
	}
	current = d.shareFS
	d.mu.Unlock()
	return mapError(op(current))
}

// cleanPath strips the rootPath prefix semantics. SMB share paths are
// relative to the share root and must not have a leading '/'. Empty
// path maps to "." (the share root). ".." never walks above the root.
func (d *smbMount) cleanPath(requested string) string {
	requested = strings.ReplaceAll(requested, "\\", "/")
	root := strings.Trim(pathconfine.NormalizeRoot(d.rootPath), "/")
	var parts []string
	rootParts := 0
	if root != "" && root != "." {
		parts = append(parts, strings.Split(root, "/")...)
		rootParts = len(parts)
	}
	for _, seg := range strings.Split(requested, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(parts) > rootParts {
				parts = parts[:len(parts)-1]
			}
		default:
			parts = append(parts, seg)
		}
	}
	if len(parts) == 0 {
		return "."
	}
	return strings.Join(parts, "/")
}

// confinedPath rejects user paths that would leave the configured root.
func (d *smbMount) confinedPath(requested string) (string, error) {
	requested = strings.ReplaceAll(requested, "\\", "/")
	if _, err := pathconfine.Confine(d.rootPath, requested); err != nil {
		return "", err
	}
	return d.cleanPath(requested), nil
}

// Stat returns file/directory metadata.
func (d *SMBDriver) stat(path string) (api.FileInfo, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.FileInfo{}, api.ErrNotConnected
	}
	defer release()

	var info api.FileInfo
	cp, err := m.resolvePathWithReconnect("stat", path, true)
	if err != nil {
		return api.FileInfo{}, err
	}

	err = m.withReconnect("stat", func(client *smb2.Share) error {
		fi, err := client.Stat(cp)
		if err != nil {
			return err
		}
		info = api.FileInfo{
			Name:    fi.Name(),
			Path:    path,
			IsDir:   fi.IsDir(),
			Size:    fi.Size(),
			ModTime: fi.ModTime().Unix(),
			Mode:    uint32(fi.Mode()),
		}
		return nil
	})

	return info, err
}

// ListDir returns entries in directory at path.
func (d *SMBDriver) listdir(path string) ([]api.FileInfo, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()

	cp, err := m.resolvePathWithReconnect("list_dir", path, true)
	if err != nil {
		return nil, err
	}
	var result []api.FileInfo

	err = m.withReconnect("list_dir", func(client *smb2.Share) error {
		files, err := client.ReadDir(cp)
		if err != nil {
			return err
		}

		var out []api.FileInfo
		for _, f := range files {
			name := f.Name()
			if name == "." || name == ".." {
				continue
			}
			childPath := path
			if !strings.HasSuffix(childPath, "/") {
				childPath += "/"
			}
			childPath += name
			out = append(out, api.FileInfo{
				Name:    name,
				Path:    childPath,
				IsDir:   f.IsDir(),
				Size:    f.Size(),
				ModTime: f.ModTime().Unix(),
				Mode:    uint32(f.Mode()),
			})
		}
		result = out
		return nil
	})

	return result, err
}

// listBatch is how many entries one SMB directory read hands over.
const listBatch = 512

// ListDirFunc implements api.DirStreamer: the directory is read a batch at a
// time. A connection lost before the first batch is made again; one lost later
// fails the listing, which cannot resume where it was.
func (d *SMBDriver) ListDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
	return observe.List(&d.observed, path, yield, func(yield func(api.FileInfo) error) error {
		return d.listDirFunc(ctx, path, yield)
	})
}

func (d *SMBDriver) listDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
	done, yield := d.log.Load().TimeListing(yield)
	defer done()
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return err
	}

	cp, err := m.resolvePathWithReconnect("list_dir", path, true)
	if err != nil {
		return err
	}
	var dir *smb2.File
	var batch []os.FileInfo
	var end error
	err = m.withReconnect("list_dir", func(client *smb2.Share) error {
		f, err := client.Open(cp)
		if err != nil {
			return err
		}
		batch, end = f.Readdir(listBatch)
		if end != nil && !errors.Is(end, io.EOF) {
			_ = f.Close()
			return end
		}
		dir = f
		return nil
	})
	if err != nil {
		return err
	}
	defer dir.Close()

	prefix := path
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	for {
		for _, f := range batch {
			name := f.Name()
			if name == "." || name == ".." {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := yield(api.FileInfo{
				Name:    name,
				Path:    prefix + name,
				IsDir:   f.IsDir(),
				Size:    f.Size(),
				ModTime: f.ModTime().Unix(),
				Mode:    uint32(f.Mode()),
			}); err != nil {
				return err
			}
		}
		if errors.Is(end, io.EOF) {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		batch, end = dir.Readdir(listBatch)
		if end != nil && !errors.Is(end, io.EOF) {
			return end
		}
	}
}

// OpenFile opens a file for reading.
func (d *SMBDriver) openfile(path string) (io.ReadCloser, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}

	cp, err := m.resolvePathWithReconnect("open_file", path, true)
	if err != nil {
		release()
		return nil, err
	}
	var file *smb2.File

	err = m.withReconnect("open_file", func(client *smb2.Share) error {
		f, err := client.Open(cp)
		if err != nil {
			return err
		}
		file = f
		return nil
	})

	if err != nil {
		release()
		return nil, err
	}
	return &leasedFile{File: file, release: release}, nil
}

// readAt implements api.RangeReader using SMB's native offset reads.
func (d *SMBDriver) readAt(path string, offset, length int64) ([]byte, error) {
	r, err := d.openfile(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	ra, ok := r.(io.ReaderAt)
	if !ok {
		return nil, api.ErrNotSupported
	}
	return api.ReadAtReader(ra, offset, length)
}

// ReadAt implements api.RangeReader using SMB's native offset reads.
func (d *SMBDriver) ReadAt(ctx context.Context, path string, offset, length int64) ([]byte, error) {
	defer d.log.Load().Time("read_at")()
	return observe.Await(ctx, &d.observed, "read_at", path, func() ([]byte, error) { return d.readAt(path, offset, length) })
}

// CreateFile opens/truncates a file for writing.
func (d *SMBDriver) createfile(path string) (io.WriteCloser, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}

	cp, err := m.resolvePathWithReconnect("create_file", path, true)
	if err != nil {
		release()
		return nil, err
	}
	if cp == "." {
		release()
		return nil, &api.DriverError{Code: 13, Message: "cannot write to root directory"}
	}

	var file *smb2.File

	err = m.withReconnect("create_file", func(client *smb2.Share) error {
		f, err := client.Create(cp)
		if err != nil {
			return err
		}
		file = f
		return nil
	})

	if err != nil {
		release()
		return nil, err
	}
	return &leasedFile{File: file, release: release}, nil
}

// Mkdir creates a directory with 0755 perms.
func (d *SMBDriver) mkdir(path string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	cp, err := m.resolvePathWithReconnect("mkdir", path, true)
	if err != nil {
		return err
	}
	return m.withReconnect("mkdir", func(client *smb2.Share) error {
		return client.Mkdir(cp, 0755)
	})
}

// Remove deletes a file, or a directory with its contents. A path that does
// not exist returns api.ErrNotFound.
func (d *SMBDriver) remove(path string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	cp, err := m.resolvePathWithReconnect("remove", path, false)
	if err != nil {
		return err
	}
	if cp == "." {
		return &api.DriverError{Code: 13, Message: "cannot remove root directory"}
	}

	// lost is the failure of a connection that may have carried the delete
	// out, and refused is set once the server has answered that it will not.
	var lost error
	refused := false
	err = m.withReconnect("remove", func(client *smb2.Share) error {
		err := client.Remove(cp)
		switch {
		case err == nil:
		case errors.Is(err, os.ErrNotExist):
			if lost != nil {
				// The path may have been there until the first try.
				return fmt.Errorf("connection lost during remove, and the path is gone: %w", lost)
			}
			return api.ErrNotFound
		case isConnError(err):
			lost = err
		default:
			refused = true
		}
		return err
	})
	if !refused {
		return err
	}

	// The path exists: a directory with contents is removed recursively, and
	// anything else is refused again. RemoveAll reports a missing path as
	// success, so it is never the first to look.
	return m.withReconnect("remove", func(client *smb2.Share) error {
		return client.RemoveAll(cp)
	})
}

// Rename moves or renames a file/directory.
func (d *SMBDriver) rename(oldPath, newPath string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	absOld, err := m.resolvePathWithReconnect("rename", oldPath, false)
	if err != nil {
		return err
	}
	absNew, err := m.resolvePathWithReconnect("rename", newPath, false)
	if err != nil {
		return err
	}

	return m.withReconnect("rename", func(client *smb2.Share) error {
		return client.Rename(absOld, absNew)
	})
}

// leasedFile retains the mount until the remote handle is closed.
type leasedFile struct {
	*smb2.File
	release func()
	once    sync.Once
	busy    sync.Mutex
}

// Read holds off Close, which clears the handle a read in progress is using.
func (f *leasedFile) Read(p []byte) (int, error) {
	f.busy.Lock()
	defer f.busy.Unlock()
	return f.File.Read(p)
}

func (f *leasedFile) Close() error {
	f.busy.Lock()
	defer f.busy.Unlock()
	defer f.once.Do(f.release)
	return f.File.Close()
}

// Context-aware api.Driver methods; each delegates the blocking call and
// returns as soon as the context is cancelled.

func (d *SMBDriver) Mount(ctx context.Context, config map[string]string) error {
	log := oplog.New(ctx, "smb")
	defer log.Time("mount")()
	return d.observed.Mount(ctx, func() error { return d.mount(config, log) })
}

func (d *SMBDriver) Unmount(ctx context.Context) error {
	defer d.log.Load().Time("unmount")()
	return d.observed.Unmount(ctx, func() error { return d.unmount() })
}

func (d *SMBDriver) Stat(ctx context.Context, path string) (api.FileInfo, error) {
	defer d.log.Load().Time("stat")()
	return observe.Await(ctx, &d.observed, "stat", path, func() (api.FileInfo, error) { return d.stat(path) })
}

func (d *SMBDriver) ListDir(ctx context.Context, path string) ([]api.FileInfo, error) {
	defer d.log.Load().Time("list_dir")()
	return observe.Await(ctx, &d.observed, "list_dir", path, func() ([]api.FileInfo, error) { return d.listdir(path) })
}

func (d *SMBDriver) OpenFile(ctx context.Context, path string) (io.ReadCloser, error) {
	defer d.log.Load().Time("open_file")()
	return observe.Open(ctx, &d.observed, path, func() (io.ReadCloser, error) { return d.openfile(path) })
}

func (d *SMBDriver) CreateFile(ctx context.Context, path string) (io.WriteCloser, error) {
	defer d.log.Load().Time("create_file")()
	return observe.Create(ctx, &d.observed, "create_file", path, func() (io.WriteCloser, error) { return d.createfile(path) })
}

func (d *SMBDriver) Mkdir(ctx context.Context, path string) error {
	defer d.log.Load().Time("mkdir")()
	return observe.AwaitErr(ctx, &d.observed, "mkdir", path, func() error { return d.mkdir(path) })
}

func (d *SMBDriver) Remove(ctx context.Context, path string) error {
	defer d.log.Load().Time("remove")()
	return observe.AwaitErr(ctx, &d.observed, "remove", path, func() error { return d.remove(path) })
}

func (d *SMBDriver) Rename(ctx context.Context, oldPath, newPath string) error {
	defer d.log.Load().Time("rename")()
	return observe.AwaitErr(ctx, &d.observed, "rename", oldPath, func() error { return d.rename(oldPath, newPath) })
}
