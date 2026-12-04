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

	"github.com/antimatter-studios/go-networkfs/internal/mountslot"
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
	connected bool
	baseURL   string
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
	// Per-mount transport counters fed by api.CountingTransport. The
	// host-side IOStatsCollector polls a Snapshot() each tick.
	stats *api.MountStats
}

// Name returns the driver identifier
func (d *WebDAVDriver) Name() string {
	return "webdav"
}

// Stats implements api.StatsProvider so the MountManager can hand
// our transport counters back through the C ABI.
func (d *WebDAVDriver) Stats() *api.MountStats { return d.stats }

// Mount establishes a WebDAV client.
//
// Config keys (all strings):
//
//	url   - full base URL (e.g. https://webdav.example.com). Takes precedence.
//	host  - host name (used only if url is empty)
//	port  - port number as string (used only if url is empty)
//	user  - username
//	pass  - password
//	path  - URL-space prefix prepended to every request (e.g. /username)
//
// gowebdav.NewClient does not actually dial, so Mount is essentially
// validate-only; real connection errors surface on the first request.
func (d *WebDAVDriver) Mount(mountID int, config map[string]string) (err error) {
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
		portStr := ""
		if p := config["port"]; p != "" {
			port, convErr := strconv.Atoi(p)
			if convErr != nil {
				return &api.DriverError{Code: 11, Message: "invalid port: " + p}
			}
			if port == 80 || port == 8080 {
				scheme = "http"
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
	next := WebDAVDriver{pool: mountslot.NewTransport(), connected: true}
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
	next.stats = &api.MountStats{}
	next.transport = &restoredAuthority{
		base:      &collectionRedirects{base: api.NewCountingTransport(&digestRequestURI{base: next.pool, password: pass, sessions: sessions}, next.stats)},
		authority: next.authority,
	}
	next.client.SetTransport(next.transport)

	// Optional: validate with Connect (may no-op depending on server).
	if connErr := next.client.Connect(); connErr != nil {
		return &api.DriverError{Code: 12, Message: "webdav connect failed: " + connErr.Error()}
	}

	old := d.pool
	*d = next
	published = true
	old.Retire()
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
func (d *WebDAVDriver) Unmount(mountID int) error {
	d.pool.Retire()
	d.pool = nil
	d.client = nil
	d.connected = false
	return nil
}

// fullPath prepends pathPrefix to the requested path, ensuring exactly
// one slash between them. Mirrors the source driver's logic.
func (d *WebDAVDriver) fullPath(requested string) string {
	if d.pathPrefix == "" {
		return requested
	}

	cleanPath := d.pathPrefix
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

// Stat retrieves file/directory metadata.
func (d *WebDAVDriver) Stat(mountID int, path string) (info api.FileInfo, err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][Stat] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 20, Message: fmt.Sprintf("panic in Stat: %v", r)}
			info = api.FileInfo{}
		}
	}()

	if !d.connected || d.client == nil {
		return api.FileInfo{}, api.ErrNotConnected
	}

	info, err = d.stat(d.fullPath(path))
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
func (d *WebDAVDriver) ListDir(mountID int, path string) (infos []api.FileInfo, err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][ListDir] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 21, Message: fmt.Sprintf("panic in ListDir: %v", r)}
			infos = nil
		}
	}()

	out, err := api.CollectDir(func(yield func(api.FileInfo) error) error {
		return d.ListDirFunc(context.Background(), mountID, path, yield)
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
func (d *WebDAVDriver) OpenFile(mountID int, path string) (rc io.ReadCloser, err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][OpenFile] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 22, Message: fmt.Sprintf("panic in OpenFile: %v", r)}
			rc = nil
		}
	}()

	if !d.connected || d.client == nil {
		return nil, api.ErrNotConnected
	}

	stream, readErr := d.client.ReadStream(d.fullPath(path))
	if readErr != nil {
		return nil, readErr
	}
	return stream, nil
}

// webdavWriter stages data for a PUT followed by a committing MOVE.
type webdavWriter struct {
	buf    uploadbuffer.Buffer
	driver *WebDAVDriver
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
	if w.driver == nil || w.driver.client == nil {
		return api.ErrNotConnected
	}

	temporary := path.Join(path.Dir(w.path), ".networkfs-upload-"+rand.Text())
	fullTemporary := w.driver.fullPath(temporary)
	// A failed PUT can still leave part of the upload behind, so both a
	// failed PUT and a failed MOVE remove this save's temporary resource.
	// The target itself is never removed.
	discard := func(err error) error {
		if cleanupErr := w.driver.client.Remove(fullTemporary); cleanupErr != nil && !gowebdav.IsErrNotFound(cleanupErr) {
			return fmt.Errorf("webdav save: %w; temporary upload cleanup failed: %v", err, cleanupErr)
		}
		return err
	}
	upload := w.upload
	if upload == nil {
		upload = func(full string, data *io.SectionReader) error {
			client := gowebdav.NewAuthClient(w.driver.clientRoot, w.driver.auth)
			client.SetTransport(w.driver.transport)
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

func (d *WebDAVDriver) CreateFile(mountID int, path string) (io.WriteCloser, error) {
	if !d.connected || d.client == nil {
		return nil, api.ErrNotConnected
	}
	// The upload stays with the mount it was begun on.
	mounted := *d
	d = &mounted
	w := &webdavWriter{driver: d, path: path}
	w.commit = func(fullTemporary string) error {
		return d.rename(fullTemporary, d.fullPath(path))
	}
	return w, nil
}

// Mkdir creates a single directory.
func (d *WebDAVDriver) Mkdir(mountID int, path string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][Mkdir] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 24, Message: fmt.Sprintf("panic in Mkdir: %v", r)}
		}
	}()

	if !d.connected || d.client == nil {
		return api.ErrNotConnected
	}
	full := d.fullPath(path)
	if err := d.client.Mkdir(full, 0755); err != nil {
		return err
	}
	// gowebdav reports MKCOL's 405 as success. A server answers 405 for any
	// resource already at the path, a regular file included, so success is
	// confirmed by a directory actually being there. One that already
	// existed counts: the caller asked for a directory, and one is there.
	info, err := d.stat(full)
	if err != nil {
		return err
	}
	if !info.IsDir {
		return &api.DriverError{Code: api.ErrExists.Code, Message: "mkdir " + path + ": a file that is not a directory exists"}
	}
	return nil
}

// Remove deletes a file or directory. gowebdav's Remove handles both,
// but fall through to RemoveAll if it fails (e.g. non-empty directory).
func (d *WebDAVDriver) Remove(mountID int, path string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][Remove] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 25, Message: fmt.Sprintf("panic in Remove: %v", r)}
		}
	}()

	if !d.connected || d.client == nil {
		return api.ErrNotConnected
	}

	full := d.fullPath(path)
	if rmErr := d.client.Remove(full); rmErr == nil {
		return nil
	}
	return d.client.RemoveAll(full)
}

// Rename moves/renames a file or directory (overwrite=true).
func (d *WebDAVDriver) Rename(mountID int, oldPath, newPath string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[WebDAV][PANIC][Rename] %v\n%s\n", r, debug.Stack())
			err = &api.DriverError{Code: 26, Message: fmt.Sprintf("panic in Rename: %v", r)}
		}
	}()

	if !d.connected || d.client == nil {
		return api.ErrNotConnected
	}
	return d.rename(d.fullPath(oldPath), d.fullPath(newPath))
}
