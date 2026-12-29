// sftp/sftp.go - SFTP filesystem driver
//
// This package implements the api.Driver interface for SFTP
// connections over SSH. It provides read/write access to remote
// SFTP servers.
//
// Migrated from an earlier Go backend (sftp.go).

package sftp

import (
	"context"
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

	"github.com/antimatter-studios/go-networkfs/internal/mountslot"
	"github.com/antimatter-studios/go-networkfs/internal/observe"
	"github.com/antimatter-studios/go-networkfs/internal/oplog"
	"github.com/antimatter-studios/go-networkfs/internal/pathconfine"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

var _ api.RenameOverer = (*SFTPDriver)(nil)

// Driver type ID - must match dispatcher registry
const DriverTypeID = 2

func init() {
	// Register this driver with the global registry
	api.RegisterDriver(DriverTypeID, func() api.Driver {
		return &SFTPDriver{}
	})
}

// SFTPDriver implements the Driver interface for SFTP connections
type SFTPDriver struct {
	// log is the current mount's (api.WithLogger).
	log atomic.Pointer[oplog.Log]
	// observed is the current mount's observer (api.WithObserver).
	observed observe.Slot
	mounts   mountslot.Slot[*sftpMount]
}

type sftpMount struct {
	log         *oplog.Log
	mu          sync.Mutex
	host        string
	port        int
	user        string
	pass        string
	rootPath    string
	useSSHAgent bool
	hostKey     ssh.HostKeyCallback
	sshConn     *ssh.Client
	client      *sftp.Client
	// lister lists directories on a channel of its own (list.go).
	lister *dirReader
	// Per-mount transport counters fed by api.CountingConn. The
	// host-side IOStatsCollector polls a Snapshot() each tick. We
	// wrap the conn before SSH negotiation so encrypted bytes (the
	// actual wire traffic) are what's counted.
	stats *api.MountStats
}

// Name returns the driver identifier
func (d *SFTPDriver) Name() string {
	return "sftp"
}

// Stats implements api.StatsProvider so the MountManager can hand our
// transport counters back through the C ABI.
func (d *SFTPDriver) Stats() *api.MountStats { return d.mounts.Stats() }

// portFrom reads the config's port, or the protocol's own.
func portFrom(config map[string]string) (int, error) {
	if config["port"] == "" {
		return 22, nil
	}
	port, err := strconv.Atoi(config["port"])
	if err != nil {
		return 0, &api.DriverError{Code: 11, Message: "invalid port: " + config["port"]}
	}
	return port, nil
}

// CheckConfig implements api.ConfigChecker.
func (d *SFTPDriver) CheckConfig(config map[string]string) error {
	if config["host"] == "" {
		return &api.DriverError{Code: 10, Message: "config missing 'host'"}
	}
	_, err := portFrom(config)
	return err
}

// Mount establishes SFTP connection
// Config expects: host, port, user, pass, root, use_ssh_agent
func (d *SFTPDriver) mount(config map[string]string, log *oplog.Log) error {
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

	useAgent := config["use_ssh_agent"] == "true" || config["use_ssh_agent"] == "1"
	hostKey, err := buildHostKeyCallback(config["known_hosts"], config["insecure_host_key"] == "true" || config["insecure_host_key"] == "1")
	if err != nil {
		return err
	}

	m := &sftpMount{
		log:         log,
		host:        host,
		port:        port,
		user:        user,
		pass:        pass,
		rootPath:    rootPath,
		stats:       &api.MountStats{},
		useSSHAgent: useAgent,
		hostKey:     hostKey,
	}
	if err := m.connect(); err != nil {
		return &api.DriverError{Code: 12, Message: "connection failed: " + err.Error()}
	}
	d.mounts.Replace(m, m.stats, m.close, nil)
	d.log.Store(log)
	return nil
}

func (d *sftpMount) connect() error {
	if d.user == "" {
		return fmt.Errorf("missing required sftp user")
	}

	addr := net.JoinHostPort(d.host, strconv.Itoa(d.port))

	auths := []ssh.AuthMethod{}
	if d.pass != "" {
		auths = append(auths, ssh.Password(d.pass))
	}

	if d.useSSHAgent {
		sshAgentSock := os.Getenv("SSH_AUTH_SOCK")
		if sshAgentSock != "" {
			agentConn, err := net.Dial("unix", sshAgentSock)
			if err == nil {
				defer agentConn.Close()
				auths = append(auths, ssh.PublicKeysCallback(agent.NewClient(agentConn).Signers))
			}
		}
	}

	if len(auths) == 0 {
		return fmt.Errorf("no authentication method provided (set pass or use_ssh_agent)")
	}

	sshConfig := &ssh.ClientConfig{
		User:            d.user,
		Auth:            auths,
		HostKeyCallback: d.hostKey,
		Timeout:         5 * time.Second,
	}

	// Dial TCP ourselves so we can wrap the conn with api.CountingConn
	// before the SSH layer is built on top. ssh.Dial would do this in
	// one step but hides the underlying conn — we need it for byte
	// accounting. Once we have the SSH client, sftp.NewClient layers
	// the SFTP subsystem on the same encrypted channel.
	rawConn, err := net.DialTimeout("tcp", addr, sshConfig.Timeout)
	if err != nil {
		return fmt.Errorf("ssh dial failed: %w", err)
	}
	counted := api.WrapConn(rawConn, d.stats)

	sshClientConn, chans, reqs, err := ssh.NewClientConn(counted, addr, sshConfig)
	if err != nil {
		counted.Close()
		return fmt.Errorf("ssh dial failed: %w", err)
	}
	sshConn := ssh.NewClient(sshClientConn, chans, reqs)

	sftpClient, err := sftp.NewClient(sshConn)
	if err != nil {
		sshConn.Close()
		return fmt.Errorf("sftp client failed: %w", err)
	}

	d.sshConn = sshConn
	d.client = sftpClient
	return nil
}

// buildHostKeyCallback enforces SSH host-key verification unless the caller
// explicitly opted out with insecure_host_key. An empty known_hosts path uses
// ~/.ssh/known_hosts; a missing file fails closed.
func buildHostKeyCallback(knownHostsPath string, insecure bool) (ssh.HostKeyCallback, error) {
	if insecure {
		return ssh.InsecureIgnoreHostKey(), nil
	}
	if knownHostsPath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("sftp: cannot locate known_hosts: %v (set known_hosts or insecure_host_key=true)", err)
		}
		knownHostsPath = home + "/.ssh/known_hosts"
	}
	cb, err := knownhosts.New(knownHostsPath)
	if err != nil {
		return nil, fmt.Errorf("sftp: known_hosts %q unusable: %v (set known_hosts or insecure_host_key=true)", knownHostsPath, err)
	}
	return cb, nil
}

// Unmount closes SFTP connection
func (d *SFTPDriver) unmount() error {
	return d.mounts.Clear()
}

func (d *sftpMount) close() error {
	var err error
	if d.lister != nil {
		_ = d.lister.close()
		d.lister = nil
	}
	if d.sshConn != nil {
		err = d.sshConn.Close()
		if errors.Is(err, net.ErrClosed) {
			err = nil
		}
		d.sshConn = nil
	}
	if d.client != nil {
		// Closing SSH stops the receiver even if the server ignores channel EOF.
		// Wait reports the error that ended the receiver, expected during teardown.
		_ = d.client.Wait()
		d.client = nil
	}
	return err
}

// resolvePath confines requested to this mount's root and resolves symlinks
// inside the root so a link cannot lead an operation outside it. When
// followFinal is false the last component is left as named, so removing or
// renaming a symlink acts on the link itself, not its target.
func (m *sftpMount) resolvePath(client *sftp.Client, requested string, followFinal bool) (string, error) {
	lexical, err := pathconfine.Confine(m.rootPath, requested)
	if err != nil {
		return "", err
	}
	configRoot := pathconfine.NormalizeRoot(m.rootPath)
	if configRoot == "/" {
		return lexical, nil
	}
	realRoot, err := client.RealPath(configRoot)
	if err != nil {
		realRoot = configRoot
	}
	realRoot = path.Clean(realRoot)
	candidate := path.Join(realRoot, strings.TrimPrefix(lexical, configRoot))
	return resolveUnderRoot(client, realRoot, candidate, followFinal, 0)
}

func resolveUnderRoot(client *sftp.Client, root, abs string, followFinal bool, depth int) (string, error) {
	if depth > 40 {
		return "", fmt.Errorf("sftp: too many levels of symbolic links resolving %q", abs)
	}
	clean := path.Clean(abs)
	root = path.Clean(root)
	if root != "/" && clean != root && !strings.HasPrefix(clean, root+"/") {
		return "", fmt.Errorf("%w: %q resolves outside %q", pathconfine.ErrEscape, abs, root)
	}
	if clean == root {
		return root, nil
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(clean, root), "/")
	parts := strings.Split(rel, "/")
	cur := root
	for i, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return "", fmt.Errorf("%w: %q escapes %q", pathconfine.ErrEscape, abs, root)
		}
		cand := path.Join(cur, part)
		last := i == len(parts)-1
		if last && !followFinal {
			return cand, nil
		}
		fi, err := client.Lstat(cand)
		if err != nil {
			return path.Join(append([]string{cand}, parts[i+1:]...)...), nil
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			target, err := client.ReadLink(cand)
			if err != nil {
				return "", err
			}
			if !path.IsAbs(target) {
				target = path.Join(path.Dir(cand), target)
			}
			next := path.Join(append([]string{target}, parts[i+1:]...)...)
			return resolveUnderRoot(client, root, next, true, depth+1)
		}
		cur = cand
	}
	return cur, nil
}

// isConnError checks if error is a connection error that warrants reconnect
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
		strings.Contains(msg, "connection lost")
}

// withReconnect retries an operation on this mount, even if a remount has
// already published another one. Only the goroutine that sees the failed
// connection still installed needs to reconnect.
//
// A nil client is a connection lost to a reconnect that failed, so the
// operation begins by connecting. It never means unmounted: an ended mount is
// out of the slot, and the operations still holding it close it when they end.
func (d *sftpMount) withReconnect(name string, op func(*sftp.Client) error) error {
	d.mu.Lock()
	current := d.client
	d.mu.Unlock()
	cause := net.ErrClosed // lost before this operation began
	if current != nil {
		if cause = op(current); !isConnError(cause) {
			return cause
		}
	}

	d.mu.Lock()
	if d.client == current || d.client == nil {
		_ = d.close()
		if retryErr := d.log.Reconnect(name, cause, d.connect); retryErr != nil {
			d.mu.Unlock()
			return retryErr
		}
	}
	current = d.client
	d.mu.Unlock()
	return op(current)
}

// Stat retrieves file/directory info
func (d *SFTPDriver) stat(path string) (api.FileInfo, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.FileInfo{}, api.ErrNotConnected
	}
	defer release()

	var info api.FileInfo

	err := m.withReconnect("stat", func(client *sftp.Client) error {
		absPath, err := m.resolvePath(client, path, true)
		if err != nil {
			return err
		}
		fi, err := client.Stat(absPath)
		if err != nil {
			return mapMissing(err, client.Stat, absPath)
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

// ListDir returns directory entries
func (d *SFTPDriver) listdir(path string) ([]api.FileInfo, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()

	var result []api.FileInfo

	err := m.withReconnect("list_dir", func(client *sftp.Client) error {
		absPath, err := m.resolvePath(client, path, true)
		if err != nil {
			return mapMissing(err, client.Stat, absPath)
		}
		files, err := client.ReadDir(absPath)
		if err != nil {
			return mapMissing(notDirectory(err, absPath, path, client.Stat), client.Stat, absPath)
		}

		prefix := path
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		var out []api.FileInfo
		for _, f := range files {
			if f.Name() == "." || f.Name() == ".." {
				continue
			}
			out = append(out, api.FileInfo{
				Name:    f.Name(),
				Path:    prefix + f.Name(),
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

// OpenFile returns a reader for file contents
func (d *SFTPDriver) openfile(path string) (io.ReadCloser, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}

	var file *sftp.File

	err := m.withReconnect("open_file", func(client *sftp.Client) error {
		absPath, err := m.resolvePath(client, path, true)
		if err != nil {
			return err
		}
		f, err := client.Open(absPath)
		if err != nil {
			return mapMissing(err, client.Stat, absPath)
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

// CreateFile returns a writer for file creation
func (d *SFTPDriver) createfile(path string) (io.WriteCloser, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}

	var file *sftp.File

	err := m.withReconnect("create_file", func(client *sftp.Client) error {
		absPath, err := m.resolvePath(client, path, true)
		if err != nil {
			return err
		}
		f, err := client.Create(absPath)
		if err != nil {
			return mapMissing(err, client.Stat, absPath)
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

// Mkdir creates a directory
func (d *SFTPDriver) mkdir(path string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	return m.withReconnect("mkdir", func(client *sftp.Client) error {
		absPath, err := m.resolvePath(client, path, true)
		if err != nil {
			return err
		}
		return mapMissing(client.Mkdir(absPath), client.Stat, absPath)
	})
}

// removeNode deletes absPath: a file directly, or a directory after deleting
// everything inside it recursively. Lstat is used so a symbolic link is
// removed itself, never followed into its target.
func removeNode(client *sftp.Client, absPath string) error {
	fi, err := client.Lstat(absPath)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return client.Remove(absPath)
	}
	entries, err := client.ReadDir(absPath)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
			continue
		}
		if err := removeNode(client, path.Join(absPath, name)); err != nil {
			return err
		}
	}
	return client.RemoveDirectory(absPath)
}

// Remove deletes a file or a directory and, for a directory, everything
// below it recursively.
func (d *SFTPDriver) remove(path string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	return m.withReconnect("remove", func(client *sftp.Client) error {
		absPath, err := m.resolvePath(client, path, false)
		if err != nil {
			return err
		}
		return mapMissing(removeNode(client, absPath), client.Lstat, absPath)
	})
}

// readlink returns the target stored in the symbolic link at path. The target
// is reported as the server has it, not resolved against rootPath.
func (d *SFTPDriver) readlink(path string) (string, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return "", api.ErrNotConnected
	}
	defer release()

	var target string

	err := m.withReconnect("readlink", func(client *sftp.Client) error {
		absPath, err := m.resolvePath(client, path, false)
		if err != nil {
			return err
		}
		t, err := client.ReadLink(absPath)
		if err != nil {
			return mapMissing(err, client.Lstat, absPath)
		}
		target = t
		return nil
	})
	return target, err
}

// symlink creates linkPath pointing at target. Only linkPath is under the
// mount's rootPath; target is stored verbatim because the server resolves a
// relative target from linkPath's directory.
func (d *SFTPDriver) symlink(target, linkPath string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	return m.withReconnect("symlink", func(client *sftp.Client) error {
		absLinkPath, err := m.resolvePath(client, linkPath, false)
		if err != nil {
			return err
		}
		return mapMissing(client.Symlink(target, absLinkPath), client.Lstat, absLinkPath)
	})
}

// statfs returns the space on the filesystem holding path, as the server
// reports it through statvfs@openssh.com.
func (d *SFTPDriver) statfs(path string) (api.FSInfo, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.FSInfo{}, api.ErrNotConnected
	}
	defer release()

	var info api.FSInfo

	err := m.withReconnect("statfs", func(client *sftp.Client) error {
		absPath, err := m.resolvePath(client, path, true)
		if err != nil {
			return err
		}
		vfs, err := client.StatVFS(absPath)
		if err != nil {
			return mapMissing(err, client.Stat, absPath)
		}
		info = api.FSInfo{
			Total:     vfs.TotalSpace(),
			Free:      vfs.FreeSpace(),
			Available: vfs.Frsize * vfs.Bavail,
		}
		if info.Total >= info.Free {
			info.Used = info.Total - info.Free
		}
		return nil
	})
	if err != nil {
		return api.FSInfo{}, err
	}
	return info, nil
}

// Rename moves/renames a file
func (d *SFTPDriver) rename(oldPath, newPath string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	return m.withReconnect("rename", func(client *sftp.Client) error {
		absOldPath, err := m.resolvePath(client, oldPath, false)
		if err != nil {
			return err
		}
		absNewPath, err := m.resolvePath(client, newPath, false)
		if err != nil {
			return err
		}
		return mapMissing(client.Rename(absOldPath, absNewPath), client.Lstat, absOldPath, path.Dir(absNewPath))
	})
}

// renameOver moves oldPath to newPath with the server's
// posix-rename@openssh.com extension, which replaces an existing target
// atomically. A server without the extension reports OS_UNSUPPORTED, which
// becomes api.ErrNotSupported; the move is never emulated with remove and
// rename.
func (d *SFTPDriver) renameOver(oldPath, newPath string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	err := m.withReconnect("rename_over", func(client *sftp.Client) error {
		absOldPath, err := m.resolvePath(client, oldPath, false)
		if err != nil {
			return err
		}
		absNewPath, err := m.resolvePath(client, newPath, false)
		if err != nil {
			return err
		}
		return mapMissing(client.PosixRename(absOldPath, absNewPath), client.Lstat, absOldPath, path.Dir(absNewPath))
	})
	if errors.Is(err, sftp.ErrSSHFxOpUnsupported) {
		return fmt.Errorf("%w: the SFTP server has no posix-rename@openssh.com extension", api.ErrNotSupported)
	}
	return err
}

// RenameOver implements api.RenameOverer through posix-rename@openssh.com.
func (d *SFTPDriver) RenameOver(ctx context.Context, oldPath, newPath string) error {
	defer d.log.Load().Time("rename_over")()
	return observe.AwaitErr(ctx, &d.observed, "rename_over", oldPath, func() error { return d.renameOver(oldPath, newPath) })
}

// leasedFile retains the mount until the remote handle is closed.
type leasedFile struct {
	*sftp.File
	release func()
	once    sync.Once
}

func (f *leasedFile) Close() error {
	defer f.once.Do(f.release)
	return f.File.Close()
}

// Context-aware api.Driver methods; each delegates the blocking call and
// returns as soon as the context is cancelled.

func (d *SFTPDriver) Mount(ctx context.Context, config map[string]string) error {
	log := oplog.New(ctx, "sftp")
	defer log.Time("mount")()
	return d.observed.Mount(ctx, func() error { return d.mount(config, log) })
}

func (d *SFTPDriver) Unmount(ctx context.Context) error {
	defer d.log.Load().Time("unmount")()
	return d.observed.Unmount(ctx, func() error { return d.unmount() })
}

func (d *SFTPDriver) Stat(ctx context.Context, path string) (api.FileInfo, error) {
	defer d.log.Load().Time("stat")()
	return observe.Await(ctx, &d.observed, "stat", path, func() (api.FileInfo, error) { return d.stat(path) })
}

func (d *SFTPDriver) ListDir(ctx context.Context, path string) ([]api.FileInfo, error) {
	defer d.log.Load().Time("list_dir")()
	return observe.Await(ctx, &d.observed, "list_dir", path, func() ([]api.FileInfo, error) { return d.listdir(path) })
}

func (d *SFTPDriver) OpenFile(ctx context.Context, path string) (io.ReadCloser, error) {
	defer d.log.Load().Time("open_file")()
	return observe.Open(ctx, &d.observed, path, func() (io.ReadCloser, error) { return d.openfile(path) })
}

func (d *SFTPDriver) CreateFile(ctx context.Context, path string) (io.WriteCloser, error) {
	defer d.log.Load().Time("create_file")()
	return observe.Create(ctx, &d.observed, "create_file", path, func() (io.WriteCloser, error) { return d.createfile(path) })
}

func (d *SFTPDriver) Mkdir(ctx context.Context, path string) error {
	defer d.log.Load().Time("mkdir")()
	return observe.AwaitErr(ctx, &d.observed, "mkdir", path, func() error { return d.mkdir(path) })
}

func (d *SFTPDriver) Remove(ctx context.Context, path string) error {
	defer d.log.Load().Time("remove")()
	return observe.AwaitErr(ctx, &d.observed, "remove", path, func() error { return d.remove(path) })
}

func (d *SFTPDriver) Rename(ctx context.Context, oldPath, newPath string) error {
	defer d.log.Load().Time("rename")()
	return observe.AwaitErr(ctx, &d.observed, "rename", oldPath, func() error { return d.rename(oldPath, newPath) })
}

// Readlink implements api.Readlinker.
func (d *SFTPDriver) Readlink(ctx context.Context, path string) (string, error) {
	defer d.log.Load().Time("readlink")()
	return observe.Await(ctx, &d.observed, "readlink", path, func() (string, error) { return d.readlink(path) })
}

// Symlink implements api.Symlinker.
func (d *SFTPDriver) Symlink(ctx context.Context, target, linkPath string) error {
	defer d.log.Load().Time("symlink")()
	return observe.AwaitErr(ctx, &d.observed, "symlink", linkPath, func() error { return d.symlink(target, linkPath) })
}

// readAt implements api.RangeReader using SFTP's native offset reads.
func (d *SFTPDriver) readAt(path string, offset, length int64) ([]byte, error) {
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

// ReadAt implements api.RangeReader using SFTP's native offset reads.
func (d *SFTPDriver) ReadAt(ctx context.Context, path string, offset, length int64) ([]byte, error) {
	defer d.log.Load().Time("read_at")()
	return observe.Await(ctx, &d.observed, "read_at", path, func() ([]byte, error) { return d.readAt(path, offset, length) })
}

// StatFS implements api.StatFSer.
func (d *SFTPDriver) StatFS(ctx context.Context, path string) (api.FSInfo, error) {
	defer d.log.Load().Time("statfs")()
	return observe.Await(ctx, &d.observed, "statfs", path, func() (api.FSInfo, error) { return d.statfs(path) })
}
