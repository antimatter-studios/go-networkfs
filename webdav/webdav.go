// webdav/webdav.go - WebDAV filesystem driver
//
// This package implements the api.Driver interface for WebDAV
// connections. It provides read/write access to remote WebDAV servers
// using the github.com/studio-b12/gowebdav client library.
//
// Migrated from an earlier Go backend (webdav.go).
//
// Defensive panic-recover blocks are intentionally preserved on every
// interface method because the upstream gowebdav library has a history
// of panicking on malformed responses.

package webdav

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/antimatter-studios/go-networkfs/internal/mountslot"
	// Renamed because the integration tests have a helper called observe.
	observer "github.com/antimatter-studios/go-networkfs/internal/observe"
	"github.com/antimatter-studios/go-networkfs/internal/oplog"
	"github.com/antimatter-studios/go-networkfs/internal/pathconfine"
	"github.com/antimatter-studios/go-networkfs/internal/uploadbuffer"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/antimatter-studios/go-networkfs/pkg/fsutil"
	"github.com/studio-b12/gowebdav"
)

// Driver type ID - must match dispatcher registry
const DriverTypeID = 5

func init() {
	// Register this driver with the global registry
	api.RegisterDriver(DriverTypeID, func() api.Driver {
		return &WebDAVDriver{}
	})
}

// WebDAVDriver implements the Driver interface for WebDAV connections
type WebDAVDriver struct {
	// log is the current mount's (api.WithLogger).
	log atomic.Pointer[oplog.Log]
	// observed is the current mount's observer (api.WithObserver).
	observed observer.Slot
	mounts   mountslot.Slot[*webdavMount]
	ctxMu    sync.RWMutex
	opCtx    context.Context
}

// enterContext binds the requests the blocking call makes to ctx and returns
// a cleanup that drops the binding once the call has returned.
func (d *WebDAVDriver) currentContext() context.Context {
	d.ctxMu.RLock()
	ctx := d.opCtx
	d.ctxMu.RUnlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (d *WebDAVDriver) enterContext(ctx context.Context) func() {
	d.ctxMu.Lock()
	d.opCtx = ctx
	d.ctxMu.Unlock()
	stop := context.AfterFunc(ctx, func() {
		d.ctxMu.RLock()
		defer d.ctxMu.RUnlock()
		if d.opCtx != ctx {
			return
		}
		m, release := d.mounts.Acquire()
		if m != nil {
			m.pool.CloseActive()
			release()
		}
	})
	return func() {
		stop()
		d.ctxMu.Lock()
		if d.opCtx == ctx {
			d.opCtx = nil
		}
		d.ctxMu.Unlock()
	}
}

// webdavMount is one mount. A call reads the driver's current mount once and stays on
// it, and an upload stays on it until it is closed.
type webdavMount struct {
	log     *oplog.Log
	baseURL string
	// clientRoot is the root URL gowebdav is given for baseURL, and authority
	// maps it back to baseURL's (#116; see ipv6_authority.go).
	clientRoot string
	authority  authority
	user       string
	pass       string
	pathPrefix string
	client     *gowebdav.Client
	// auth and transport are shared with the short-lived clients that carry
	// a conditional request's If header (see conditionalClient), so those
	// requests reuse the negotiated authentication and are counted in stats.
	auth      gowebdav.Authorizer
	transport http.RoundTripper
	// pool holds the mount's connections, below everything in transport.
	pool *mountslot.Transport
}

// Name returns the driver identifier
func (d *WebDAVDriver) Name() string {
	return "webdav"
}

// Stats implements api.StatsProvider so the MountManager can hand
// our transport counters back through the C ABI.
func (d *WebDAVDriver) Stats() *api.MountStats { return d.mounts.Stats() }

// Mount establishes a WebDAV client.
//
// Config keys (all strings):
//
//	url    - full base URL (e.g. https://webdav.example.com). Takes precedence.
//	host   - host name (used only if url is empty)
//	port   - port number as string (used only if url is empty)
//	scheme - "https" (default) or "http"; used only if url is empty. Cleartext
//	         HTTP is never chosen implicitly for port 80 or 8080.
//	user   - username
//	pass  - password
//	path  - URL-space prefix prepended to every request (e.g. /username)
//
// gowebdav.NewClient does not actually dial, so Mount is essentially
// validate-only; real connection errors surface on the first request.
func (d *WebDAVDriver) mount(config map[string]string, log *oplog.Log) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][Mount] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 12, Message: fmt.Sprintf("panic in mount: %v", r)}
		}
	}()

	user := config["user"]
	pass := config["pass"]
	pathPrefix := config["path"]

	var baseURL string
	if u := config["url"]; u != "" {
		baseURL = u
	} else {
		host := config["host"]
		if host == "" {
			return &api.DriverError{Code: 10, Message: "webdav: missing required config 'host' (or 'url')"}
		}

		scheme := "https"
		if s := strings.ToLower(strings.TrimSpace(config["scheme"])); s != "" {
			switch s {
			case "http", "https":
				scheme = s
			default:
				return &api.DriverError{Code: 11, Message: "invalid webdav scheme: " + config["scheme"] + " (want http or https)"}
			}
		}
		portStr := ""
		if p := config["port"]; p != "" {
			port, convErr := strconv.Atoi(p)
			if convErr != nil {
				return &api.DriverError{Code: 11, Message: "invalid port: " + p}
			}
			if port != 0 {
				portStr = fmt.Sprintf(":%d", port)
			}
		}

		baseURL = fmt.Sprintf("%s://%s%s", scheme, host, portStr)
	}

	baseURL, parseErr := canonicalBaseURL(baseURL)
	if parseErr != nil {
		return &api.DriverError{Code: 11, Message: "invalid webdav URL: " + parseErr.Error()}
	}
	baseURL, parseErr = clientRoot(baseURL)
	if parseErr != nil {
		return &api.DriverError{Code: 11, Message: "invalid webdav URL: " + parseErr.Error()}
	}

	// The current mount stays as it is until this one has connected.
	next := &webdavMount{log: log, pool: mountslot.NewTransport()}
	published := false
	defer func() {
		if !published {
			next.pool.Retire()
		}
	}()

	next.baseURL = baseURL
	next.clientRoot, next.authority = standInRoot(baseURL)
	next.user = user
	next.pass = pass
	next.pathPrefix = pathPrefix

	sessions := &digestSessions{}
	next.auth = newAuthorizer(user, pass, sessions)
	next.client = gowebdav.NewAuthClient(next.clientRoot, next.auth)
	next.client.SetInterceptor(func(_ string, rq *http.Request) {
		d.ctxMu.RLock()
		ctx := d.opCtx
		d.ctxMu.RUnlock()
		if ctx != nil {
			*rq = *rq.WithContext(ctx)
		}
	})

	// Wire a CountingTransport into gowebdav's underlying http.Client so
	// every PROPFIND / GET / PUT / MKCOL / DELETE flows through our
	// per-mount byte counters. SetTransport assigns directly to the
	// client's *http.Client.Transport. The mount's own connection pool is at
	// the bottom, so that ending the mount can close it.
	//
	// digestRequestURI sits below the counters, at the wire, so every request
	// that goes out carries a Digest response signed for the URI it requests
	// (#99), whatever path the mount's url holds.
	//
	// collectionRedirects sits above the counters, so a request it re-sends
	// to a collection's slash-terminated URL is counted as the second
	// request it is. It also sits above digestRequestURI: the re-sent request
	// carries the Digest response gowebdav signed for the URL without the
	// slash, and only a transport below it can sign it again for the URL it
	// goes out with (#95).
	//
	// restoredAuthority sits above everything, so every transport below it,
	// and the server, sees the mount's real authority (#116).
	stats := &api.MountStats{}
	next.transport = &restoredAuthority{
		base:      &collectionRedirects{base: api.NewCountingTransport(&digestRequestURI{base: next.pool, password: pass, sessions: sessions}, stats)},
		authority: next.authority,
	}
	next.client.SetTransport(next.transport)

	// Optional: validate with Connect (may no-op depending on server).
	if connErr := next.client.Connect(); connErr != nil {
		return &api.DriverError{Code: 12, Message: "webdav connect failed: " + connErr.Error()}
	}

	published = true
	d.mounts.Replace(next, stats, nil, next.pool.Retire)
	d.log.Store(log)
	return nil
}

func canonicalBaseURL(baseURL string) (string, error) {
	parsedURL, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	if parsedURL.Scheme == "http" && parsedURL.Port() == "80" || parsedURL.Scheme == "https" && parsedURL.Port() == "443" {
		parsedURL.Host = strings.TrimSuffix(parsedURL.Host, ":"+parsedURL.Port())
		return parsedURL.String(), nil
	}
	return baseURL, nil
}

// clientRoot is the base URL in the form gowebdav takes it: its path
// unescaped. gowebdav escapes every segment of the base URL joined with the
// request path, so a collection the mount URL names escaped -- /dav%20root --
// would go out escaped twice, as /dav%2520root, on every request line, MOVE
// Destination and If header resource (#117).
func clientRoot(baseURL string) (string, error) {
	parsedURL, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	root := parsedURL.Scheme + "://"
	if parsedURL.User != nil {
		root += parsedURL.User.String() + "@"
	}
	return root + parsedURL.Host + parsedURL.Path, nil
}

// Unmount closes the mount's idle connections, and the others as their
// requests finish.
func (d *WebDAVDriver) unmount() error {
	return d.mounts.Clear()
}

// fullPath prepends pathPrefix to the requested path, ensuring exactly
// one slash between them. Mirrors the source driver's logic.
func (m *webdavMount) fullPath(requested string) string {
	if m.pathPrefix == "" {
		return requested
	}

	cleanPath := m.pathPrefix
	if !strings.HasPrefix(cleanPath, "/") {
		cleanPath = "/" + cleanPath
	}
	if strings.HasSuffix(cleanPath, "/") {
		cleanPath = strings.TrimRight(cleanPath, "/")
	}

	req := requested
	if !strings.HasPrefix(req, "/") {
		req = "/" + req
	}

	return cleanPath + req
}

// safeFullPath validates that requested stays inside pathPrefix before
// building the request path. It is lexical only: WebDAV has no standard
// READLINK or canonical-realpath property, so a symlink on the server can
// still resolve outside pathPrefix (issue #310). Confining symlinks needs
// server-side configuration or a non-standard property contract.
func (m *webdavMount) safeFullPath(requested string) (string, error) {
	root := m.pathPrefix
	if root == "" {
		root = "/"
	}
	if _, err := pathconfine.Confine(root, requested); err != nil {
		return "", err
	}
	return m.fullPath(requested), nil
}

// Stat retrieves file/directory metadata.
func (d *WebDAVDriver) stat(ctx context.Context, path string) (info api.FileInfo, err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][Stat] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 20, Message: fmt.Sprintf("panic in Stat: %v", r)}
			info = api.FileInfo{}
		}
	}()

	m, release := d.mounts.Acquire()
	if m == nil {
		return api.FileInfo{}, api.ErrNotConnected
	}
	defer release()

	full, err := m.safeFullPath(path)
	if err != nil {
		return api.FileInfo{}, err
	}
	info, err = m.statContext(ctx, full)
	if err != nil {
		return api.FileInfo{}, err
	}
	if info.Name == "" {
		info.Name = fsutil.NameFromPath(path)
	}
	info.Path = path
	return info, nil
}

// ListDir returns directory entries.
func (d *WebDAVDriver) listdir(ctx context.Context, path string) (infos []api.FileInfo, err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][ListDir] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 21, Message: fmt.Sprintf("panic in ListDir: %v", r)}
			infos = nil
		}
	}()

	out, err := api.CollectDir(func(yield func(api.FileInfo) error) error {
		return d.listDirFunc(ctx, path, yield)
	})
	if err != nil {
		return nil, err
	}
	// An empty directory is an empty list, which marshals as [] and not null.
	if out == nil {
		out = []api.FileInfo{}
	}
	return out, nil
}

// OpenFile returns a reader for file contents.
func (d *WebDAVDriver) openfile(ctx context.Context, path string) (rc io.ReadCloser, err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][OpenFile] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 22, Message: fmt.Sprintf("panic in OpenFile: %v", r)}
			rc = nil
		}
	}()

	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()

	full, err := m.safeFullPath(path)
	if err != nil {
		return nil, err
	}
	stream, readErr := m.get(ctx, full)
	if readErr != nil {
		return nil, readErr
	}
	return stream, nil
}

// readAt implements api.RangeReader with an HTTP Range request.
func (d *WebDAVDriver) readAt(ctx context.Context, path string, offset, length int64) (data []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][ReadAt] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 22, Message: fmt.Sprintf("panic in ReadAt: %v", r)}
			data = nil
		}
	}()
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()
	full, err := m.safeFullPath(path)
	if err != nil {
		return nil, err
	}
	return m.getRange(ctx, full, offset, length)
}

// ReadAt implements api.RangeReader with a Range header.
func (d *WebDAVDriver) ReadAt(ctx context.Context, path string, offset, length int64) ([]byte, error) {
	defer d.log.Load().Time("read_at")()
	defer d.enterContext(ctx)()
	return observer.Await(ctx, &d.observed, "read_at", path, func() ([]byte, error) { return d.readAt(ctx, path, offset, length) })
}

// webdavWriter stages data for a PUT followed by a committing MOVE.
type webdavWriter struct {
	buf    uploadbuffer.Buffer
	mount  *webdavMount
	path   string
	closed bool
	// commit moves the uploaded temporary resource (a full server path) onto
	// the target. CreateFile's replaces whatever is there; CreateFileIfMatch's
	// carries the caller's precondition.
	commit func(fullTemporary string) error
	// revision is what a conditional save's commit established as the
	// revision of the state it wrote, or "" (see CreateFileIfMatch).
	revision string
	// upload PUTs the buffered contents to the temporary resource (a full
	// server path). CreateFile's creates missing parent directories as
	// gowebdav's Write does; CreateFileIfMatch's creates nothing (#90).
	upload func(fullTemporary string, data *io.SectionReader) error
}

// Revision implements api.RevisionWriter.
func (w *webdavWriter) Revision() string { return w.revision }

func (w *webdavWriter) Write(p []byte) (n int, err error) {
	if w.closed {
		return 0, fmt.Errorf("writer closed")
	}
	return w.buf.Write(p)
}

// Abort implements api.Aborter: the staged upload is dropped before any of
// it is sent.
func (w *webdavWriter) Abort() error {
	if w.closed {
		return nil
	}
	w.closed = true
	return w.buf.Discard()
}

func (w *webdavWriter) Close() (err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][Write] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 23, Message: fmt.Sprintf("panic in Close/Write: %v", r)}
		}
	}()

	if w.closed {
		return nil
	}
	w.closed = true

	return w.buf.Finish(w.save)
}

func (w *webdavWriter) save(data *io.SectionReader) error {
	if w.mount == nil || w.mount.client == nil {
		return api.ErrNotConnected
	}

	temporary := path.Join(path.Dir(w.path), ".networkfs-upload-"+rand.Text())
	fullTemporary, err := w.mount.safeFullPath(temporary)
	if err != nil {
		return err
	}
	// A failed PUT can still leave part of the upload behind, so both a
	// failed PUT and a failed MOVE remove this save's temporary resource.
	// The target itself is never removed.
	discard := func(err error) error {
		if cleanupErr := w.mount.client.Remove(fullTemporary); cleanupErr != nil && !gowebdav.IsErrNotFound(cleanupErr) {
			return fmt.Errorf("webdav save: %w; temporary upload cleanup failed: %v", err, cleanupErr)
		}
		return err
	}
	upload := w.upload
	if upload == nil {
		upload = func(full string, data *io.SectionReader) error {
			client := gowebdav.NewAuthClient(w.mount.clientRoot, w.mount.auth)
			client.SetTransport(w.mount.transport)
			return writeUpload(client, full, data)
		}
	}
	if err := upload(fullTemporary, data); err != nil {
		return discard(err)
	}
	if err := w.commit(fullTemporary); err != nil {
		return discard(err)
	}
	return nil
}

func (d *WebDAVDriver) createfile(path string) (io.WriteCloser, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()
	full, err := m.safeFullPath(path)
	if err != nil {
		return nil, err
	}
	// The upload stays with the mount it was begun on.
	w := &webdavWriter{mount: m, path: path}
	w.commit = func(fullTemporary string) error {
		return m.rename("create_file", fullTemporary, full)
	}
	return w, nil
}

// Mkdir creates a single directory.
func (d *WebDAVDriver) mkdir(path string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][Mkdir] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 24, Message: fmt.Sprintf("panic in Mkdir: %v", r)}
		}
	}()

	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()
	full, err := m.safeFullPath(path)
	if err != nil {
		return err
	}
	if err := m.client.Mkdir(full, 0755); err != nil {
		return err
	}
	// gowebdav reports MKCOL's 405 as success. A server answers 405 for any
	// resource already at the path, a regular file included, so success is
	// confirmed by a directory actually being there. One that already
	// existed counts: the caller asked for a directory, and one is there.
	info, err := m.statContext(d.currentContext(), full)
	if err != nil {
		return err
	}
	if !info.IsDir {
		return &api.DriverError{Code: api.ErrExists.Code, Message: "mkdir " + path + ": a file that is not a directory exists"}
	}
	return nil
}

// Remove deletes a file, or a directory with its contents. A path that does
// not exist returns api.ErrNotFound. gowebdav reports DELETE's 404 as success,
// so the status is read from the recorder. The DELETE is sent once: a repeat
// answered 404 would hide why the first one failed.
func (d *WebDAVDriver) remove(path string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][Remove] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 25, Message: fmt.Sprintf("panic in Remove: %v", r)}
		}
	}()

	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	client, recorder := m.conditionalClient(http.MethodDelete, "")
	ctx := d.currentContext()
	client.SetInterceptor(func(_ string, request *http.Request) {
		*request = *request.WithContext(ctx)
	})
	full, err := m.safeFullPath(path)
	if err != nil {
		return err
	}
	err = client.Remove(full)
	if failure := recorder.failure(full); failure != nil {
		return failure
	}
	if recorder.status == http.StatusNotFound {
		return api.ErrNotFound
	}
	return err
}

// Rename moves/renames a file or directory (overwrite=true).
func (d *WebDAVDriver) rename(op, oldPath, newPath string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][Rename] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 26, Message: fmt.Sprintf("panic in Rename: %v", r)}
		}
	}()

	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()
	oldFull, err := m.safeFullPath(oldPath)
	if err != nil {
		return err
	}
	newFull, err := m.safeFullPath(newPath)
	if err != nil {
		return err
	}
	return m.rename(op, oldFull, newFull)
}

// Context-aware api.Driver methods; each delegates the blocking call and
// returns as soon as the context is cancelled.

func (d *WebDAVDriver) Mount(ctx context.Context, config map[string]string) error {
	log := oplog.New(ctx, "webdav")
	defer log.Time("mount")()
	defer d.enterContext(ctx)()
	return d.observed.Mount(ctx, func() error { return d.mount(config, log) })
}

func (d *WebDAVDriver) Unmount(ctx context.Context) error {
	defer d.log.Load().Time("unmount")()
	defer d.enterContext(ctx)()
	return d.observed.Unmount(ctx, func() error { return d.unmount() })
}

func (d *WebDAVDriver) Stat(ctx context.Context, path string) (api.FileInfo, error) {
	defer d.log.Load().Time("stat")()
	defer d.enterContext(ctx)()
	return observer.Await(ctx, &d.observed, "stat", path, func() (api.FileInfo, error) { return d.stat(ctx, path) })
}

func (d *WebDAVDriver) ListDir(ctx context.Context, path string) ([]api.FileInfo, error) {
	defer d.enterContext(ctx)()
	return observer.Await(ctx, &d.observed, "list_dir", path, func() ([]api.FileInfo, error) { return d.listdir(ctx, path) })
}

func (d *WebDAVDriver) OpenFile(ctx context.Context, path string) (io.ReadCloser, error) {
	defer d.log.Load().Time("open_file")()
	defer d.enterContext(ctx)()
	return observer.Open(ctx, &d.observed, path, func() (io.ReadCloser, error) { return d.openfile(ctx, path) })
}

func (d *WebDAVDriver) CreateFile(ctx context.Context, path string) (io.WriteCloser, error) {
	defer d.log.Load().Time("create_file")()
	defer d.enterContext(ctx)()
	return observer.Create(ctx, &d.observed, "create_file", path, func() (io.WriteCloser, error) { return d.createfile(path) })
}

func (d *WebDAVDriver) Mkdir(ctx context.Context, path string) error {
	defer d.log.Load().Time("mkdir")()
	defer d.enterContext(ctx)()
	return observer.AwaitErr(ctx, &d.observed, "mkdir", path, func() error { return d.mkdir(path) })
}

func (d *WebDAVDriver) Remove(ctx context.Context, path string) error {
	defer d.log.Load().Time("remove")()
	defer d.enterContext(ctx)()
	return observer.AwaitErr(ctx, &d.observed, "remove", path, func() error { return d.remove(path) })
}

func (d *WebDAVDriver) Rename(ctx context.Context, oldPath, newPath string) error {
	defer d.log.Load().Time("rename")()
	defer d.enterContext(ctx)()
	return observer.AwaitErr(ctx, &d.observed, "rename", oldPath, func() error { return d.rename("rename", oldPath, newPath) })
}
