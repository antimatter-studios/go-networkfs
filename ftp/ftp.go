// ftp/ftp.go - FTP filesystem driver
//
// This package implements the api.Driver interface for FTP/FTPS
// connections. It provides read/write access to remote FTP servers.
//
// Migrated from an earlier Go backend (ftp.go).

package ftp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/antimatter-studios/go-networkfs/internal/observe"
	"github.com/antimatter-studios/go-networkfs/internal/oplog"
	"github.com/antimatter-studios/go-networkfs/internal/pathconfine"
	"github.com/antimatter-studios/go-networkfs/internal/sentinel"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/antimatter-studios/goftp"
)

// Driver type ID - must match dispatcher registry
const DriverTypeID = 1

func init() {
	// Register this driver with the global registry
	api.RegisterDriver(DriverTypeID, func() api.Driver {
		return &FTPDriver{}
	})
}

// FTPDriver implements the Driver interface for FTP connections
type FTPDriver struct {
	// log is the current mount's (api.WithLogger).
	log atomic.Pointer[oplog.Log]
	// observed is the current mount's observer (api.WithObserver).
	observed observe.Slot
	mu       sync.Mutex
	rootPath string
	// client is nil only while nothing is mounted. A closed pool is a
	// connection lost to a reconnect that failed, which the next operation
	// tries to make again.
	client *pool
	// waits is the mount's, kept here so that its end can cancel them while a
	// reconnect replaces client.
	waits atomic.Pointer[waits]
	// Per-mount transport counters fed by api.CountingConn. The
	// host-side IOStatsCollector polls a Snapshot() each tick. For
	// FTPS we count *ciphertext* on the wire (the conn is wrapped
	// before the TLS layer) — that matches what an external network
	// monitor would see.
	stats *api.MountStats
}

// Name returns the driver identifier
func (d *FTPDriver) Name() string {
	return "ftp"
}

// Stats implements api.StatsProvider so the MountManager can hand our
// transport counters back through the C ABI.
func (d *FTPDriver) Stats() *api.MountStats {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stats
}

func (d *FTPDriver) current() (*pool, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.client, d.rootPath
}

// portFrom reads the config's port, or the protocol's own.
func portFrom(config map[string]string) (int, error) {
	if config["port"] == "" {
		return 21, nil
	}
	port, err := strconv.Atoi(config["port"])
	if err != nil {
		return 0, fmt.Errorf("invalid port %q: must be an integer", config["port"])
	}
	return port, nil
}

// poolSizeFrom reads pool_size, or the default when the key is absent.
func poolSizeFrom(config map[string]string) (int, error) {
	raw := strings.TrimSpace(config["pool_size"])
	if raw == "" {
		return defaultPoolSize, nil
	}
	size, err := strconv.Atoi(raw)
	if err != nil || size <= 0 {
		return 0, &api.DriverError{
			Code:    10,
			Message: fmt.Sprintf("config pool_size must be a positive integer, got %q", raw),
		}
	}
	return size, nil
}

// keepaliveIntervalFrom reads keepalive_interval, or the default when the
// key is absent.
func keepaliveIntervalFrom(config map[string]string) (time.Duration, error) {
	raw := strings.TrimSpace(config["keepalive_interval"])
	if raw == "" {
		return defaultKeepaliveInterval, nil
	}
	interval, err := time.ParseDuration(raw)
	if err != nil || interval <= 0 {
		return 0, &api.DriverError{
			Code:    10,
			Message: fmt.Sprintf("config keepalive_interval must be a positive duration, got %q", raw),
		}
	}
	return interval, nil
}

// CheckConfig implements api.ConfigChecker.
func (d *FTPDriver) CheckConfig(config map[string]string) error {
	if config["host"] == "" {
		return fmt.Errorf("missing required field 'host' in mount config")
	}
	if _, err := portFrom(config); err != nil {
		return err
	}
	if _, err := poolSizeFrom(config); err != nil {
		return err
	}
	_, err := keepaliveIntervalFrom(config)
	return err
}

// Mount establishes FTP connection.
//
// Config expects: host, port, user, pass, root, ftps, pool_size,
// keepalive_interval.
//
// Errors are classified into human-readable categories so callers can
// tell apart "host is wrong" from "credentials are wrong" from "remote
// path doesn't exist" without parsing FTP server strings themselves.
// The mount-time rootPath check is load-bearing: without it, a bad
// root would only surface on the first listDir() call, which the
// FileProvider shell catches and turns back into a generic error.
func (d *FTPDriver) mount(config map[string]string, log *oplog.Log) error {
	if err := d.CheckConfig(config); err != nil {
		return err
	}
	host := config["host"]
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
	poolSize, err := poolSizeFrom(config)
	if err != nil {
		return err
	}
	keepalive, err := keepaliveIntervalFrom(config)
	if err != nil {
		return err
	}

	ftps := config["ftps"] == "true" || config["ftps"] == "1"
	var tlsCfg *tls.Config
	if ftps {
		tlsCfg, err = tlsConfigFrom(config, host)
		if err != nil {
			return err
		}
	}

	stats := &api.MountStats{}
	ending := newWaits()
	address := net.JoinHostPort(strings.TrimPrefix(strings.TrimSuffix(host, "]"), "["), strconv.Itoa(port))
	client, err := connect(address, user, pass, tlsCfg, stats, ending, poolSize, keepalive)
	if err != nil {
		return classifyFTPConnectError(err, host, port, user)
	}
	entries, err := client.ReadDir(rootPath)
	if err != nil {
		_ = client.Close()
		return classifyFTPPathError(err, rootPath)
	}
	// Some servers, vsftpd among them, list a root that does not exist as an
	// empty one. After an empty listing, ask whether it is really there.
	if len(entries) == 0 && client.missing(rootPath) {
		_ = client.Close()
		return fmt.Errorf("remote path %q does not exist: %w", rootPath, api.ErrNotFound)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if old := d.waits.Swap(ending); old != nil {
		old.cancel()
	}
	if d.client != nil {
		_ = d.client.Close()
	}
	d.client = client
	d.rootPath = rootPath
	d.stats = stats
	d.log.Store(log)
	return nil
}

// classifyFTPConnectError turns the raw dial/login error into a message
// that names the likely cause (bad host, refused port, timeout, TLS
// mismatch, bad credentials) instead of a generic "connection failed".
// The original error is kept at the end for the log.
func classifyFTPConnectError(err error, host string, port int, user string) error {
	if err == nil {
		return nil
	}
	if isFTPAuthError(err) {
		who := user
		if who == "" {
			who = "anonymous"
		}
		return fmt.Errorf("authentication failed for user %q (check username/password): %v", who, err)
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "no such host"),
		strings.Contains(msg, "server misbehaving"),
		strings.Contains(msg, "dns"):
		return fmt.Errorf("cannot resolve host %q (check the hostname): %v", host, err)
	case strings.Contains(msg, "connection refused"):
		return fmt.Errorf("%s:%d refused the connection (is the FTP server running on that port?): %v", host, port, err)
	case strings.Contains(msg, "i/o timeout"),
		strings.Contains(msg, "deadline exceeded"):
		return fmt.Errorf("timed out connecting to %s:%d (check host/port/firewall): %v", host, port, err)
	case strings.Contains(msg, "no route to host"),
		strings.Contains(msg, "network is unreachable"):
		return fmt.Errorf("network unreachable for %s:%d: %v", host, port, err)
	case strings.Contains(msg, "connection reset"):
		return fmt.Errorf("%s:%d reset the connection (wrong port or TLS mismatch?): %v", host, port, err)
	case strings.Contains(msg, "tls"),
		strings.Contains(msg, "handshake"),
		strings.Contains(msg, "x509"):
		return fmt.Errorf("TLS handshake failed talking to %s:%d (check FTPS setting): %v", host, port, err)
	default:
		return fmt.Errorf("connection to %s:%d failed: %v", host, port, err)
	}
}

// ftpStatus reports the FTP reply code an error carries, or 0 when it
// carries none.
//
// The client exposes this through an interface rather than a concrete
// type, which is what lets the code below ask "what did the server
// actually say" without knowing how the error was built.
func ftpStatus(err error) int {
	if fe, ok := err.(goftp.Error); ok {
		return fe.Code()
	}
	return 0
}

// isFTPAuthError recognises the FTP auth-failed status codes.
// 530 = "Not logged in", 532 = "Need account for storing files".
func isFTPAuthError(err error) bool {
	if code := ftpStatus(err); code == 530 || code == 532 {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "530 ") ||
		strings.Contains(strings.ToLower(msg), "login incorrect")
}

// classifyFTPPathError maps the error from listing the remote root
// directory onto "path doesn't exist" / "permission denied" / generic.
func classifyFTPPathError(err error, path string) error {
	{
		switch ftpStatus(err) {
		case 550:
			return fmt.Errorf("remote path %q does not exist or is not accessible: %v", path, err)
		case 530:
			return fmt.Errorf("authentication required to access %q: %v", path, err)
		}
	}
	msg := err.Error()
	if strings.Contains(msg, "550 ") {
		return fmt.Errorf("remote path %q does not exist or is not accessible: %v", path, err)
	}
	return fmt.Errorf("failed to access remote path %q: %v", path, err)
}

// tlsConfigFrom builds the FTPS TLS configuration. Certificates are verified
// against system roots by default; ftps_insecure is the explicit opt-out and
// ftps_ca_file pins a CA bundle instead.
func tlsConfigFrom(config map[string]string, host string) (*tls.Config, error) {
	insecure := config["ftps_insecure"] == "true" || config["ftps_insecure"] == "1"
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: insecure,
		ServerName:         strings.Trim(host, "[]"),
	}
	if caFile := strings.TrimSpace(config["ftps_ca_file"]); caFile != "" {
		pemData, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("ftps_ca_file %q: %w", caFile, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemData) {
			return nil, fmt.Errorf("ftps_ca_file %q contains no usable certificates", caFile)
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}

// connect opens the first FTP client and starts a pool for the mount.
func connect(addr, user, pass string, tlsCfg *tls.Config, stats *api.MountStats, ending *waits, poolSize int, keepalive time.Duration) (*pool, error) {
	// We always inject our own dial function so the returned net.Conn is
	// wrapped in api.CountingConn before the FTP library installs its
	// protocol layer on top. The library routes *every* connection
	// through it — control and data alike — so the counters see file
	// transfers and not merely the command channel.
	//
	// For FTPS the wrap happens before TLS, so the counts are of
	// ciphertext on the wire, which is what an external monitor would
	// observe.
	dialer := &net.Dialer{Timeout: 5 * time.Second}

	cfg := goftp.Config{
		User:     user,
		Password: pass,
		// Governs reads and writes, not the dial — our DialFunc owns
		// that. Generous because it applies to each read of a data
		// transfer, and a slow link is not a broken one.
		Timeout: 30 * time.Second,
		// Connect and log in before DialConfig returns, so a bad host
		// or a wrong password fails at mount rather than at the first
		// directory listing. This used to be a Getwd() probe here; the
		// library does it now, and does it without the extra command.
		EagerConnect:       true,
		ConnectionsPerHost: 1,
		DialFunc: func(network, address string) (net.Conn, error) {
			raw, err := dialer.Dial(network, address)
			if err != nil {
				return nil, err
			}
			// Plain, even for FTPS: the library performs the handshake
			// on top of what we return, which is exactly the wrapping
			// order that makes the counters read ciphertext.
			return api.WrapConn(raw, stats), nil
		},
	}
	if user == "" {
		cfg.User = "anonymous"
		cfg.Password = ""
	}
	if tlsCfg != nil {
		cfg.TLSConfig = tlsCfg
		cfg.TLSMode = goftp.TLSImplicit
	}

	return newPool(cfg, addr, ending, poolSize, keepalive)
}

// CancelWaits implements api.WaitCanceller for the wait for a connection.
func (d *FTPDriver) CancelWaits() {
	if w := d.waits.Load(); w != nil {
		w.cancel()
	}
}

// Unmount closes FTP connection
func (d *FTPDriver) unmount() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.CancelWaits()
	if d.client != nil {
		d.client.Close()
		d.client = nil
	}
	return nil
}

// isConnError checks if error is a connection error that warrants reconnect
func (d *FTPDriver) isConnError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "use of closed network connection") ||
		strings.Contains(msg, "EOF") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "connection reset")
}

// withReconnect executes an operation, reconnecting on connection errors
func (d *FTPDriver) withReconnect(name string, client *pool, op func(*pool) error) error {
	err := op(client)
	if !d.isConnError(err) {
		return err
	}

	next, retryErr := d.reconnect(name, client, err)
	if retryErr != nil {
		return retryErr
	}
	if next == nil {
		return err
	}
	return op(next)
}

func (d *FTPDriver) reconnect(name string, failed *pool, cause error) (*pool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	current := d.client
	if current == nil || current.waits != failed.waits {
		return nil, nil
	}
	select {
	case <-current.waits.ended:
		return nil, nil
	default:
	}
	if current != failed {
		return current, nil
	}
	_ = current.Close()
	var next *pool
	err := d.log.Load().Reconnect(name, cause, func() (err error) {
		next, err = newPool(current.config, current.addr, current.waits, current.size, current.keepalive)
		return err
	})
	if err != nil {
		// The closed pool stays, with what the next attempt needs.
		return nil, err
	}
	d.client = next
	return next, nil
}

// connected returns the mount's pool for a transfer, which withReconnect
// cannot repeat. A connection already known to be lost is made again first,
// while there is nothing to repeat.
func (d *FTPDriver) connected(name string) (*pool, string, error) {
	client, rootPath := d.current()
	if client == nil {
		return nil, "", api.ErrNotConnected
	}
	if !client.isClosed() {
		return client, rootPath, nil
	}
	next, err := d.reconnect(name, client, net.ErrClosed)
	if err != nil {
		return nil, "", err
	}
	if next == nil {
		return nil, "", api.ErrNotConnected
	}
	return next, rootPath, nil
}

// Stat retrieves file/directory info.
//
// The FTP client handles the MLST/LIST distinction itself — servers that
// answer 502 to MLST are retried with LIST inside it. Its LIST -d fast path
// trusts a single entry whose name matches, which a lenient server can answer
// with a directory entry for a file. A directory answer is checked against the
// parent listing, which names the entry's real type and size.
func (d *FTPDriver) stat(path string) (api.FileInfo, error) {
	client, rootPath := d.current()
	if client == nil {
		return api.FileInfo{}, api.ErrNotConnected
	}

	if path == "" || path == "/" {
		// The root has no name. S3 and Google Drive already answer this way
		// from their own root branches, and a caller of api.Driver should not
		// have to know which backend replied.
		return api.FileInfo{Name: "", Path: "/", IsDir: true}, nil
	}

	var info api.FileInfo
	err := d.withReconnect("stat", client, func(client *pool) error {
		absPath, err := resolveFTPPath(client, rootPath, path, true)
		if err != nil {
			return err
		}
		fi, err := client.Stat(absPath)
		if err != nil {
			return client.mapStatMissing(err, absPath)
		}
		if fi.IsDir() {
			entry, err := statViaParent(client, absPath)
			switch {
			case err == nil:
				fi = entry
			case errors.Is(err, os.ErrNotExist):
				return sentinel.Wrap(err, api.ErrNotFound)
			}
		}
		info = fileInfoFrom(fi, path)
		return nil
	})

	return info, err
}

// statViaParent lists absPath's parent and returns the entry whose name
// matches its basename. Listing the parent is what works on every server
// that does not implement MLST, including one whose LIST -d answer
// describes a file as a directory.
func statViaParent(client *pool, absPath string) (os.FileInfo, error) {
	trimmed := strings.TrimRight(absPath, "/")
	parent := path.Dir(trimmed)
	name := path.Base(trimmed)
	if trimmed == "" || trimmed == "/" || name == "" || name == "." || name == "/" || parent == trimmed {
		return nil, fmt.Errorf("ftp: stat %s: %w", absPath, os.ErrNotExist)
	}

	entries, err := client.ReadDir(parent)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Name() == name {
			return entry, nil
		}
	}
	return nil, fmt.Errorf("ftp: stat %s: %w", absPath, os.ErrNotExist)
}

// fileInfoFrom converts what the FTP client reports into this package's
// own shape. `path` is the mount-relative path, which the client does
// not know: it answers about the absolute path it was asked for.
func fileInfoFrom(fi os.FileInfo, path string) api.FileInfo {
	return api.FileInfo{
		Name:    fi.Name(),
		Path:    path,
		IsDir:   fi.IsDir(),
		Size:    fi.Size(),
		ModTime: fi.ModTime().Unix(),
	}
}

// ListDir returns directory entries
func (d *FTPDriver) listdir(path string) ([]api.FileInfo, error) {
	client, rootPath := d.current()
	if client == nil {
		return nil, api.ErrNotConnected
	}

	var result []api.FileInfo

	err := d.withReconnect("list_dir", client, func(client *pool) error {
		absPath, err := resolveFTPPath(client, rootPath, path, true)
		if err != nil {
			return err
		}
		entries, err := client.ReadDir(absPath)
		if err != nil {
			return client.mapMissing(err, absPath)
		}

		prefix := path
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		var out []api.FileInfo
		for _, e := range entries {
			// Kept even though the client filters them: a server that
			// reports them anyway would otherwise put "." in a listing.
			if e.Name() == "." || e.Name() == ".." {
				continue
			}
			out = append(out, fileInfoFrom(e, prefix+e.Name()))
		}
		if len(entries) == 0 && client.missing(absPath) {
			return errMissingDir(path)
		}
		result = out
		return nil
	})

	return result, err
}

// OpenFile returns a reader for file contents
func (d *FTPDriver) openfile(path string) (io.ReadCloser, error) {
	client, rootPath, err := d.connected("open_file")
	if err != nil {
		return nil, err
	}

	absPath, err := resolveFTPPath(client, rootPath, path, true)
	if err != nil {
		return nil, err
	}

	// The client writes a file to an io.Writer rather than handing back
	// a reader, so a pipe turns the push into the pull this interface
	// promises. The transfer runs in its own goroutine and closes the
	// pipe with whatever it ended with, so the reader sees a clean EOF
	// on success and the real error otherwise.
	//
	// This deliberately does not go through withReconnect. Retrying is
	// only safe for an operation that can be repeated from the start,
	// and by the time a streaming transfer fails the caller may already
	// have read part of it — a retry would hand them the beginning of
	// the file twice.
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(client.Retrieve(absPath, pw))
	}()

	// Block until the first byte arrives or the transfer fails, so that
	// opening something unreadable is reported here rather than at the
	// caller's first Read. Callers rely on that: a missing file has
	// always been an error from OpenFile.
	first := make([]byte, 1)
	n, err := pr.Read(first)
	if err != nil && err != io.EOF {
		pr.CloseWithError(err)
		return nil, client.mapMissing(err, absPath)
	}

	return &primedReader{first: first[:n], rest: pr}, nil
}

// primedReader replays the byte OpenFile consumed to find out whether
// the transfer was going to work, then gets out of the way.
type primedReader struct {
	mu    sync.Mutex // guards first: Close may be called during a Read
	first []byte
	rest  *io.PipeReader
}

func (r *primedReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	n := copy(p, r.first)
	r.first = r.first[n:]
	r.mu.Unlock()
	if n > 0 || len(p) == 0 {
		return n, nil
	}
	return r.rest.Read(p)
}

// Close stops the transfer. The goroutine feeding the pipe unblocks on
// its next write, so abandoning a partly-read file does not leak it.
func (r *primedReader) Close() error {
	r.mu.Lock()
	r.first = nil
	r.mu.Unlock()
	return r.rest.Close()
}

// CreateFile returns a writer that streams into an upload.
//
// It used to gather the whole file in memory and send it from Close,
// which made the cost of copying a file its size in RAM. The upload now
// runs concurrently and the writer feeds it, so a large file costs a
// pipe buffer.
type ftpWriter struct {
	pw      *io.PipeWriter
	aborted chan struct{} // closed by Abort
	done    chan error
	once    sync.Once
	err     error
}

func (w *ftpWriter) Write(p []byte) (int, error) {
	return w.pw.Write(p)
}

// errUploadAborted ends the data the server is receiving with a failure, so
// it is not taken for the whole file.
var errUploadAborted = errors.New("ftp: upload aborted")

// errMountEnding ends a wait for a connection when the mount ends.
var errMountEnding = errors.New("ftp: the mount is ending")

// Abort implements api.Aborter. The server has been receiving the file since
// CreateFile, so what it keeps of it is its own affair. An upload still
// waiting for a connection is called off instead of waited for.
func (w *ftpWriter) Abort() error {
	w.once.Do(func() {
		close(w.aborted)
		w.pw.CloseWithError(errUploadAborted)
		w.err = <-w.done
		if w.err == nil {
			w.err = errUploadAborted
		}
	})
	return api.ErrPartialWrite
}

// Close ends the upload and waits for it to finish.
//
// The wait is the point: a write that the server rejects fails the
// upload goroutine, not the Write call that fed it, so without waiting
// here a failed upload would look like a successful one. Close is the
// last chance to say otherwise.
func (w *ftpWriter) Close() error {
	w.once.Do(func() {
		w.pw.Close()
		w.err = <-w.done
	})
	return w.err
}

func (d *FTPDriver) createfile(path string) (io.WriteCloser, error) {
	client, rootPath, err := d.connected("create_file")
	if err != nil {
		return nil, err
	}

	if _, err := pathconfine.Confine(rootPath, path); err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	w := &ftpWriter{pw: pw, aborted: make(chan struct{}), done: make(chan error, 1)}

	// Not through withReconnect, for the same reason as OpenFile: the
	// pipe can only be read once, so a retry would upload whatever was
	// left of it rather than the file.
	go func() {
		err := client.StoreConfined(rootPath, path, pr, w.aborted)
		// Unblock any Write still waiting on a pipe nothing is reading.
		pr.CloseWithError(err)
		w.done <- err
	}()

	return w, nil
}

// Mkdir creates a directory
func (d *FTPDriver) mkdir(dir string) error {
	client, rootPath := d.current()
	if client == nil {
		return api.ErrNotConnected
	}

	return d.withReconnect("mkdir", client, func(client *pool) error {
		absPath, err := resolveFTPPath(client, rootPath, dir, true)
		if err != nil {
			return err
		}
		return client.mapMissing(client.Mkdir(absPath), path.Dir(absPath))
	})
}

// removeNode deletes absPath: a file directly, or a directory after deleting
// everything inside it recursively. Delete and Rmdir are tried first so an
// empty, hidden or unreadable directory needs no listing, as some servers
// leave hidden names out of a listing.
func removeNode(client *pool, absPath string) error {
	if err := client.Delete(absPath); err == nil {
		return nil
	}
	rmdirErr := client.Rmdir(absPath)
	if rmdirErr == nil {
		return nil
	}
	entries, err := client.ReadDir(absPath)
	if err != nil {
		return rmdirErr
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
			continue
		}
		child := path.Join(absPath, name)
		if entry.Mode()&os.ModeSymlink != 0 {
			// Remove the link, never recurse through it into its target.
			if err := client.Delete(child); err != nil {
				return err
			}
			continue
		}
		if err := removeNode(client, child); err != nil {
			return err
		}
	}
	return client.Rmdir(absPath)
}

// Remove deletes a file or a directory and, for a directory, everything
// below it recursively.
func (d *FTPDriver) remove(path string) error {
	client, rootPath := d.current()
	if client == nil {
		return api.ErrNotConnected
	}

	return d.withReconnect("remove", client, func(client *pool) error {
		absPath, err := resolveFTPPath(client, rootPath, path, false)
		if err != nil {
			return err
		}
		entry, err := ftpEntryAt(client, absPath)
		if err != nil {
			return client.mapMissing(err, absPath)
		}
		if entry.Symlink {
			// Delete the link itself; never fall back to RMD, which some servers
			// apply to the target directory instead of the link.
			return client.mapMissing(client.Delete(absPath), absPath)
		}
		return client.mapMissing(removeNode(client, absPath), absPath)
	})
}

// Rename moves/renames a file
func (d *FTPDriver) rename(oldPath, newPath string) error {
	client, rootPath := d.current()
	if client == nil {
		return api.ErrNotConnected
	}

	return d.withReconnect("rename", client, func(client *pool) error {
		absOldPath, err := resolveFTPPath(client, rootPath, oldPath, false)
		if err != nil {
			return err
		}
		absNewPath, err := resolveFTPPath(client, rootPath, newPath, false)
		if err != nil {
			return err
		}
		err = client.Rename(absOldPath, absNewPath)
		if mapped := client.mapMissing(err, absOldPath); errors.Is(mapped, api.ErrNotFound) {
			return mapped
		}
		return client.mapMissing(err, path.Dir(absNewPath))
	})
}

// checksum returns the server-computed checksum of path, mapped onto the
// API's errors when the server offers no checksums or not this algorithm.
func (d *FTPDriver) checksum(path, algorithm string) (string, error) {
	client, rootPath := d.current()
	if client == nil {
		return "", api.ErrNotConnected
	}

	var sum string
	err := d.withReconnect("checksum", client, func(client *pool) error {
		absPath, err := resolveFTPPath(client, rootPath, path, true)
		if err != nil {
			return err
		}
		algos, err := client.ChecksumAlgorithms()
		if err != nil {
			return err
		}
		if len(algos) == 0 {
			return api.ErrNotSupported
		}
		chosen := ""
		if strings.TrimSpace(algorithm) == "" {
			chosen = algos[0]
		} else {
			want := canonicalAlgorithm(algorithm)
			for _, offered := range algos {
				if canonicalAlgorithm(offered) == want {
					chosen = offered
					break
				}
			}
			if chosen == "" {
				return fmt.Errorf("%w: %s (server offers %s)",
					api.ErrUnsupportedAlgorithm, algorithm, strings.Join(algos, ", "))
			}
		}
		sum, err = client.Checksum(absPath, chosen)
		return client.mapMissing(err, absPath)
	})
	return sum, err
}

// canonicalAlgorithm folds the spellings a caller and a server use for the
// same checksum into one: "SHA-256" and "sha256" are the same algorithm,
// and XCRC is CRC32.
func canonicalAlgorithm(algo string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(algo) {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	canon := b.String()
	switch canon {
	case "XCRC":
		return "CRC32"
	case "XSHA", "XSHA1":
		return "SHA1"
	case "XSHA256":
		return "SHA256"
	case "XSHA512":
		return "SHA512"
	case "XMD5":
		return "MD5"
	}
	return canon
}

// Context-aware api.Driver methods; each delegates the blocking call and
// returns as soon as the context is cancelled.

func (d *FTPDriver) Mount(ctx context.Context, config map[string]string) error {
	log := oplog.New(ctx, "ftp")
	defer log.Time("mount")()
	return d.observed.Mount(ctx, func() error { return d.mount(config, log) })
}

func (d *FTPDriver) Unmount(ctx context.Context) error {
	defer d.log.Load().Time("unmount")()
	return d.observed.Unmount(ctx, func() error { return d.unmount() })
}

func (d *FTPDriver) Stat(ctx context.Context, path string) (api.FileInfo, error) {
	defer d.log.Load().Time("stat")()
	return observe.Await(ctx, &d.observed, "stat", path, func() (api.FileInfo, error) { return d.stat(path) })
}

func (d *FTPDriver) ListDir(ctx context.Context, path string) ([]api.FileInfo, error) {
	defer d.log.Load().Time("list_dir")()
	return observe.Await(ctx, &d.observed, "list_dir", path, func() ([]api.FileInfo, error) { return d.listdir(path) })
}

func (d *FTPDriver) OpenFile(ctx context.Context, path string) (io.ReadCloser, error) {
	defer d.log.Load().Time("open_file")()
	return observe.Open(ctx, &d.observed, path, func() (io.ReadCloser, error) { return d.openfile(path) })
}

func (d *FTPDriver) CreateFile(ctx context.Context, path string) (io.WriteCloser, error) {
	defer d.log.Load().Time("create_file")()
	return observe.Create(ctx, &d.observed, "create_file", path, func() (io.WriteCloser, error) { return d.createfile(path) })
}

func (d *FTPDriver) Mkdir(ctx context.Context, path string) error {
	defer d.log.Load().Time("mkdir")()
	return observe.AwaitErr(ctx, &d.observed, "mkdir", path, func() error { return d.mkdir(path) })
}

func (d *FTPDriver) Remove(ctx context.Context, path string) error {
	defer d.log.Load().Time("remove")()
	return observe.AwaitErr(ctx, &d.observed, "remove", path, func() error { return d.remove(path) })
}

func (d *FTPDriver) Rename(ctx context.Context, oldPath, newPath string) error {
	defer d.log.Load().Time("rename")()
	return observe.AwaitErr(ctx, &d.observed, "rename", oldPath, func() error { return d.rename(oldPath, newPath) })
}

// readAt implements api.RangeReader with FTP REST through RetrieveFrom.
func (d *FTPDriver) readAt(path string, offset, length int64) ([]byte, error) {
	info, err := d.stat(path)
	if err != nil {
		return nil, err
	}
	if offset >= info.Size {
		return nil, io.EOF
	}
	if length == 0 {
		return []byte{}, nil
	}
	// After stat, which may have replaced the pool.
	client, rootPath, err := d.connected("read_at")
	if err != nil {
		return nil, err
	}
	absPath, err := resolveFTPPath(client, rootPath, path, true)
	if err != nil {
		return nil, err
	}
	data, err := client.RetrieveRange(absPath, offset, length)
	if err != nil {
		return nil, client.mapMissing(err, rootPath+path)
	}
	if len(data) == 0 {
		return nil, io.EOF
	}
	return data, nil
}

// ReadAt implements api.RangeReader using the server's REST offset.
func (d *FTPDriver) ReadAt(ctx context.Context, path string, offset, length int64) ([]byte, error) {
	defer d.log.Load().Time("read_at")()
	return observe.Await(ctx, &d.observed, "read_at", path, func() ([]byte, error) { return d.readAt(path, offset, length) })
}

// Checksum implements api.Checksumer through the server's HASH or legacy
// XCRC/XSHA/XMD5 commands.
func (d *FTPDriver) Checksum(ctx context.Context, path, algorithm string) (string, error) {
	defer d.log.Load().Time("checksum")()
	return observe.Await(ctx, &d.observed, "checksum", path, func() (string, error) { return d.checksum(path, algorithm) })
}
