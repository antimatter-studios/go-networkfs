// gdrive/gdrive.go - Google Drive filesystem driver
//
// This package implements the api.Driver interface for Google Drive
// via the Drive v3 REST API. Authentication uses the OAuth2 refresh
// token flow — callers supply client_id, client_secret, and a
// refresh_token obtained out-of-band.
//
// Adapted from the ext4-fskit gdrivebridge C-bridge into the unified
// go-networkfs Driver shape (dropbox.go is the template).

package gdrive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/antimatter-studios/go-networkfs/internal/bodylimit"
	"github.com/antimatter-studios/go-networkfs/internal/mountslot"
	"github.com/antimatter-studios/go-networkfs/internal/observe"
	"github.com/antimatter-studios/go-networkfs/internal/oplog"
	"github.com/antimatter-studios/go-networkfs/internal/uploadbuffer"
	"github.com/antimatter-studios/go-networkfs/internal/urlguard"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/antimatter-studios/go-networkfs/pkg/fsutil"
)

// Driver type ID - must match dispatcher registry
const DriverTypeID = 6

func init() {
	api.RegisterDriver(DriverTypeID, func() api.Driver {
		return &GDriveDriver{}
	})
}

// Service endpoints. Variables rather than constants so a mount can be pointed
// at a substitute: every request this driver makes is built from these four,
// and there is otherwise no way to exercise the request building, the token
// refresh, the pagination or the upload paths without talking to Google.
var (
	driveBase    = "https://www.googleapis.com/drive/v3"
	uploadBase   = "https://www.googleapis.com/upload/drive/v3"
	tokenInfoURL = "https://www.googleapis.com/oauth2/v1/tokeninfo"
	tokenURL     = "https://oauth2.googleapis.com/token"
)

// Response-supplied thumbnail links are only fetched from Google-owned
// hosts, besides the mount's own configured origin.
var (
	thumbnailHosts      = []string{"drive.google.com", "docs.google.com", "www.googleapis.com"}
	thumbnailSubdomains = []string{"googleusercontent.com"}
)

// GDriveDriver implements the Driver interface for Google Drive.
type GDriveDriver struct {
	// log is the current mount's (api.WithLogger).
	log atomic.Pointer[oplog.Log]
	// observed is the current mount's observer (api.WithObserver).
	observed observe.Slot
	mounts   mountslot.Slot[*gdriveMount]
}

// gdriveMount is one mount. A call reads the driver's current mount once and stays on
// it, and an upload stays on it until it is closed.
type gdriveMount struct {
	log          *oplog.Log
	clientID     string
	clientSecret string
	refreshToken string

	tokenMu     sync.Mutex
	accessToken string

	httpClient *http.Client
	// pool holds the mount's connections, below everything in httpClient.
	pool *mountslot.Transport

	// path -> Drive file ID cache. Seeded with root aliases.
	cacheMu   sync.Mutex
	pathCache map[string]string

	// Endpoints, per driver rather than per package, so one mount can be
	// pointed at a substitute without moving every other mount with it.
	driveBase    string
	uploadBase   string
	tokenInfoURL string
	tokenURL     string
}

// Stats implements api.StatsProvider so the MountManager can hand
// our transport counters back through the C ABI.
func (d *GDriveDriver) Stats() *api.MountStats { return d.mounts.Stats() }

// Name returns the driver identifier.
func (d *GDriveDriver) Name() string {
	return "gdrive"
}

// CheckConfig implements api.ConfigChecker.
func (d *GDriveDriver) CheckConfig(config map[string]string) error {
	if config["client_id"] == "" || config["client_secret"] == "" || config["refresh_token"] == "" {
		return &api.DriverError{Code: 10, Message: "gdrive: client_id, client_secret, and refresh_token are required"}
	}
	return nil
}

// Mount initialises the OAuth2 client and verifies/refreshes the access token.
//
// Config keys:
//
//	client_id      - OAuth2 client ID (required)
//	client_secret  - OAuth2 client secret (required)
//	refresh_token  - long-lived refresh token (required)
//	access_token   - optional short-lived token; refreshed on first 401
func (d *GDriveDriver) mount(config map[string]string, log *oplog.Log) error {
	opCtx := oplog.Background("mount")
	if err := d.CheckConfig(config); err != nil {
		return err
	}
	clientID := config["client_id"]
	clientSecret := config["client_secret"]
	refreshToken := config["refresh_token"]

	// The current mount stays as it is until this one has its token.
	next := &gdriveMount{log: log, pool: mountslot.NewTransport()}
	published := false
	defer func() {
		if !published {
			next.pool.Retire()
		}
	}()

	next.clientID = clientID
	next.clientSecret = clientSecret
	next.refreshToken = refreshToken
	next.accessToken = config["access_token"]
	stats := &api.MountStats{}
	next.httpClient = api.WrapHTTPClient(&http.Client{Transport: next.pool, Timeout: 30 * time.Second}, stats)

	// Endpoints default to the live service. api_base_url points them at a
	// substitute, which is what lets the driver be tested, or run against a
	// mock, without Google.
	next.driveBase, next.uploadBase = driveBase, uploadBase
	next.tokenInfoURL, next.tokenURL = tokenInfoURL, tokenURL
	if base := strings.TrimRight(config["api_base_url"], "/"); base != "" {
		next.driveBase = base + "/drive/v3"
		next.uploadBase = base + "/upload/drive/v3"
		next.tokenInfoURL = base + "/oauth2/v1/tokeninfo"
		next.tokenURL = base + "/token"
	}
	next.pathCache = map[string]string{"/": "root", "": "root"}

	if next.accessToken == "" {
		if err := next.doRefresh(opCtx); err != nil {
			return &api.DriverError{Code: 12, Message: "gdrive: initial token refresh failed: " + err.Error()}
		}
	} else if err := next.validateToken(); err != nil {
		if err := next.doRefresh(opCtx); err != nil {
			return &api.DriverError{Code: 12, Message: "gdrive: token validation and refresh failed: " + err.Error()}
		}
	}

	published = true
	d.mounts.Replace(next, stats, nil, next.pool.Retire)
	d.log.Store(log)
	return nil
}

// Unmount closes the mount's idle connections, and the others as their
// requests finish.
func (d *GDriveDriver) unmount() error {
	return d.mounts.Clear()
}

// Stat retrieves file/directory metadata.
func (d *GDriveDriver) stat(path string) (api.FileInfo, error) {
	opCtx := oplog.Background("stat")
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.FileInfo{}, api.ErrNotConnected
	}
	defer release()

	p := fsutil.NormPath(path)
	if p == "/" {
		return api.FileInfo{Name: "", Path: "/", IsDir: true}, nil
	}

	return withFreshIDs(m, func() (api.FileInfo, error) { return m.stat(opCtx, p) }, p)
}

func (m *gdriveMount) stat(opCtx context.Context, p string) (api.FileInfo, error) {
	driveID, err := m.resolvePath(opCtx, p)
	if err != nil {
		return api.FileInfo{}, err
	}

	meta, err := m.apiGET(opCtx, fmt.Sprintf(
		m.driveBase+"/files/%s?fields=name,mimeType,size,modifiedTime,trashed,parents",
		driveIDPath(driveID)))
	if err != nil {
		return api.FileInfo{}, err
	}

	info := api.FileInfo{
		Name: strOrDefault(meta["name"], fsutil.NameFromPath(p)),
		Path: p,
	}
	if mt, _ := meta["mimeType"].(string); mt == folderMime {
		info.IsDir = true
	} else {
		if sizeStr, ok := meta["size"].(string); ok {
			fmt.Sscanf(sizeStr, "%d", &info.Size)
		}
	}
	if modStr, ok := meta["modifiedTime"].(string); ok {
		if t, err := time.Parse(time.RFC3339, modStr); err == nil {
			info.ModTime = t.Unix()
		}
	}
	return info, nil
}

// ListDir returns entries in a directory.
func (d *GDriveDriver) listdir(path string) ([]api.FileInfo, error) {
	return api.CollectDir(func(yield func(api.FileInfo) error) error {
		return d.listDirFunc(context.Background(), path, yield)
	})
}

// ListDirFunc implements api.DirStreamer. Drive lets one folder hold several
// files of one name, and each is yielded.
func (d *GDriveDriver) ListDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
	return observe.List(&d.observed, path, yield, func(yield func(api.FileInfo) error) error {
		return d.listDirFunc(ctx, path, yield)
	})
}

func (d *GDriveDriver) listDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
	opCtx := oplog.Background("list_dir")
	done, yield := d.log.Load().TimeListing(yield)
	defer done()
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	p := fsutil.NormPath(path)
	fields := "nextPageToken,files(id,name,mimeType,size,modifiedTime)"
	pageToken := ""
	listURL := ""

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var res map[string]interface{}
		var err error
		if pageToken == "" {
			res, err = withFreshIDs(m, func() (map[string]interface{}, error) {
				parentID, err := m.resolvePath(opCtx, p)
				if err != nil {
					return nil, err
				}
				listURL = fmt.Sprintf(
					m.driveBase+"/files?q=%s&fields=%s&pageSize=1000",
					url.QueryEscape(fmt.Sprintf("'%s' in parents and trashed = false", parentID)),
					url.QueryEscape(fields))
				return m.apiGET(opCtx, listURL)
			}, p)
		} else {
			// Entries were yielded, so a later page is not started over.
			res, err = m.apiGET(opCtx, listURL+"&pageToken="+url.QueryEscape(pageToken))
		}
		if err != nil {
			return err
		}

		filesArr, _ := res["files"].([]interface{})
		for _, f := range filesArr {
			obj, ok := f.(map[string]interface{})
			if !ok {
				continue
			}
			name, _ := obj["name"].(string)
			mimeType, _ := obj["mimeType"].(string)
			childID, _ := obj["id"].(string)

			childPath := strings.TrimRight(p, "/") + "/" + name
			if p == "/" {
				childPath = "/" + name
			}
			m.cachePut(childPath, childID)

			entry := api.FileInfo{
				Name:  name,
				Path:  childPath,
				IsDir: mimeType == folderMime,
			}
			if sizeStr, ok := obj["size"].(string); ok {
				fmt.Sscanf(sizeStr, "%d", &entry.Size)
			}
			if modStr, ok := obj["modifiedTime"].(string); ok {
				if t, err := time.Parse(time.RFC3339, modStr); err == nil {
					entry.ModTime = t.Unix()
				}
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := yield(entry); err != nil {
				return err
			}
		}

		nextToken, _ := res["nextPageToken"].(string)
		if nextToken == "" {
			return nil
		}
		if nextToken == pageToken {
			return fmt.Errorf("gdrive: listing %s repeats its page token", p)
		}
		pageToken = nextToken
	}
}

// OpenFile returns a reader for file contents. Google Docs types are
// exported (PDF/CSV/PNG) since they are not directly downloadable.
func (d *GDriveDriver) openfile(path string) (io.ReadCloser, error) {
	opCtx := oplog.Background("open_file")
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()

	p := fsutil.NormPath(path)
	return withFreshIDs(m, func() (io.ReadCloser, error) { return m.openFile(opCtx, p) }, p)
}

func (m *gdriveMount) openFile(opCtx context.Context, p string) (io.ReadCloser, error) {
	driveID, err := m.resolvePath(opCtx, p)
	if err != nil {
		return nil, err
	}

	meta, err := m.apiGET(opCtx, fmt.Sprintf(
		m.driveBase+"/files/%s?fields=mimeType,trashed,name,parents", driveIDPath(driveID)))
	if err != nil {
		return nil, err
	}
	mimeType, _ := meta["mimeType"].(string)

	var urlStr string
	if strings.HasPrefix(mimeType, "application/vnd.google-apps.") {
		urlStr = fmt.Sprintf(
			m.driveBase+"/files/%s/export?mimeType=%s",
			driveIDPath(driveID), url.QueryEscape(exportMimeFor(mimeType)))
	} else {
		urlStr = fmt.Sprintf(m.driveBase+"/files/%s?alt=media", driveIDPath(driveID))
	}

	resp, err := m.apiRawGET(opCtx, urlStr)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// readAt implements api.RangeReader with a Drive Range request.
func (d *GDriveDriver) readAt(ctx context.Context, path string, offset, length int64) ([]byte, error) {
	opCtx := oplog.Background("read_at")
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()
	p := fsutil.NormPath(path)
	return withFreshIDs(m, func() ([]byte, error) { return m.readAt(opCtx, p, offset, length) }, p)
}

func (m *gdriveMount) readAt(opCtx context.Context, p string, offset, length int64) ([]byte, error) {
	driveID, err := m.resolvePath(opCtx, p)
	if err != nil {
		return nil, err
	}
	meta, err := m.apiGET(opCtx, fmt.Sprintf(m.driveBase+"/files/%s?fields=mimeType,size,trashed,name,parents", driveIDPath(driveID)))
	if err != nil {
		return nil, err
	}
	var size int64
	if s, ok := meta["size"].(string); ok {
		fmt.Sscanf(s, "%d", &size)
	}
	if offset >= size {
		return nil, io.EOF
	}
	if length == 0 {
		return []byte{}, nil
	}
	mimeType, _ := meta["mimeType"].(string)
	var urlStr string
	if strings.HasPrefix(mimeType, "application/vnd.google-apps.") {
		urlStr = fmt.Sprintf(m.driveBase+"/files/%s/export?mimeType=%s",
			driveIDPath(driveID), url.QueryEscape(exportMimeFor(mimeType)))
	} else {
		urlStr = fmt.Sprintf(m.driveBase+"/files/%s?alt=media", driveIDPath(driveID))
	}
	resp, err := m.apiRawGETRange(opCtx, urlStr, offset, offset+length-1)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return nil, io.EOF
	}
	if resp.StatusCode == http.StatusOK {
		if _, err := io.CopyN(io.Discard, resp.Body, offset); err != nil {
			if errors.Is(err, io.EOF) {
				return nil, io.EOF
			}
			return nil, err
		}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, length))
	if err != nil && len(data) == 0 {
		return nil, err
	}
	if len(data) == 0 {
		return nil, io.EOF
	}
	return data, nil
}

// ReadAt implements api.RangeReader with a Drive Range request.
func (d *GDriveDriver) ReadAt(ctx context.Context, path string, offset, length int64) ([]byte, error) {
	defer d.log.Load().Time("read_at")()
	return observe.Await(ctx, &d.observed, "read_at", path, func() ([]byte, error) { return d.readAt(ctx, path, offset, length) })
}

// gdriveWriter stages the media before sending Drive's multipart request.
type gdriveWriter struct {
	buf    uploadbuffer.Buffer
	mount  *gdriveMount
	path   string
	closed bool
}

func (w *gdriveWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, fmt.Errorf("writer closed")
	}
	return w.buf.Write(p)
}

// Abort implements api.Aborter: the staged upload is dropped before any of
// it is sent.
func (w *gdriveWriter) Abort() error {
	if w.closed {
		return nil
	}
	w.closed = true
	return w.buf.Discard()
}

func (w *gdriveWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	return w.buf.Finish(func(data *io.SectionReader) error {
		return withFreshIDsErr(w.mount, func() error { return w.mount.uploadFile(oplog.Background("create_file"), w.path, data) }, w.path)
	})
}

func (d *GDriveDriver) createfile(path string) (io.WriteCloser, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()
	return &gdriveWriter{mount: m, path: fsutil.NormPath(path)}, nil
}

// Mkdir creates a directory.
func (d *GDriveDriver) mkdir(path string) error {
	opCtx := oplog.Background("mkdir")
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	p := fsutil.NormPath(path)
	parent, _ := splitParent(p)
	return withFreshIDsErr(m, func() error { return m.mkdir(opCtx, p) }, parent)
}

func (m *gdriveMount) mkdir(opCtx context.Context, p string) error {
	parent, name := splitParent(p)
	parentID, err := m.resolvePath(opCtx, parent)
	if err != nil {
		return err
	}

	// Drive allows several folders of one name in a folder. Refuse a name
	// that already exists instead of creating a second one, and refuse on a
	// lookup that failed for any reason other than the name being absent.
	if _, err := m.resolvePath(opCtx, p); err == nil {
		return fmt.Errorf("%w: %s", api.ErrExists, p)
	} else if !errors.Is(err, api.ErrNotFound) {
		return err
	}

	body, _ := json.Marshal(map[string]interface{}{
		"name":     name,
		"mimeType": folderMime,
		"parents":  []string{parentID},
	})
	res, err := m.apiJSON(opCtx, "POST",
		m.driveBase+"/files?fields=id",
		body)
	if err != nil {
		return err
	}
	if id, _ := res["id"].(string); id != "" {
		m.cachePut(p, id)
	}
	return nil
}

// Remove deletes a file or directory (moves to trash in Drive terms,
// but Drive's DELETE permanently removes — we use DELETE for symmetry
// with other drivers).
func (d *GDriveDriver) remove(path string) error {
	opCtx := oplog.Background("remove")
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	p := fsutil.NormPath(path)
	return withFreshIDsErr(m, func() error { return m.remove(opCtx, p) }, p)
}

func (m *gdriveMount) remove(opCtx context.Context, p string) error {
	driveID, err := m.resolvePath(opCtx, p)
	if err != nil {
		return err
	}

	if err := m.apiDELETE(opCtx, fmt.Sprintf(
		m.driveBase+"/files/%s", driveIDPath(driveID))); err != nil {
		return err
	}
	m.cacheDeleteTree(p)
	return nil
}

// Rename moves and/or renames a file or directory. Drive requires a
// PATCH with addParents/removeParents when the parent changes.
func (d *GDriveDriver) rename(oldPath, newPath string) error {
	opCtx := oplog.Background("rename")
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	op := fsutil.NormPath(oldPath)
	np := fsutil.NormPath(newPath)

	newParent, _ := splitParent(np)
	return withFreshIDsErr(m, func() error { return m.rename(opCtx, op, np) }, op, newParent)
}

func (m *gdriveMount) rename(opCtx context.Context, op, np string) error {
	driveID, err := m.resolvePath(opCtx, op)
	if err != nil {
		return err
	}

	oldParent, _ := splitParent(op)
	newParent, newName := splitParent(np)

	if op != np {
		// Drive allows several items of one name in a folder. Refuse a
		// rename onto an existing name instead of leaving two items with
		// it. Removing the target first would lose it if the move failed,
		// because Drive cannot replace atomically.
		if _, err := m.resolvePath(opCtx, np); err == nil {
			return fmt.Errorf("%w: %s", api.ErrExists, np)
		} else if !errors.Is(err, api.ErrNotFound) {
			return err
		}
	}

	urlStr := fmt.Sprintf(m.driveBase+"/files/%s?fields=id", driveIDPath(driveID))

	if oldParent != newParent {
		oldParentID, err := m.resolvePath(opCtx, oldParent)
		if err != nil {
			return err
		}
		newParentID, err := m.resolvePath(opCtx, newParent)
		if err != nil {
			return err
		}
		urlStr += "&addParents=" + url.QueryEscape(newParentID) +
			"&removeParents=" + url.QueryEscape(oldParentID)
	}

	body, _ := json.Marshal(map[string]interface{}{"name": newName})
	if _, err := m.apiJSON(opCtx, "PATCH", urlStr, body); err != nil {
		return err
	}

	m.cacheDeleteTree(op)
	m.cacheDeleteTree(np)
	m.cachePut(np, driveID)
	return nil
}

// GetThumbnail implements api.Thumbnailer using the Drive v3 File
// resource's `thumbnailLink` field. Drive returns a short-lived signed
// URL pointing at Google's CDN (lh3.googleusercontent.com), with a
// trailing `=s<bucket>` size parameter that the CDN rewrites on demand.
// We rewrite that suffix to the requested size before fetching, so the
// CDN crops/scales server-side and we never download the full file.
//
// Returns a clear error when the file has no thumbnailLink (folders,
// freshly uploaded files Drive hasn't generated a preview for yet,
// non-previewable types like raw binaries).
func (d *GDriveDriver) getthumbnail(path string, sizePx int) ([]byte, error) {
	opCtx := oplog.Background("get_thumbnail")
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()

	p := fsutil.NormPath(path)
	return withFreshIDs(m, func() ([]byte, error) { return m.getThumbnail(opCtx, p, sizePx) }, p)
}

func (m *gdriveMount) getThumbnail(opCtx context.Context, p string, sizePx int) ([]byte, error) {
	driveID, err := m.resolvePath(opCtx, p)
	if err != nil {
		return nil, err
	}

	meta, err := m.apiGET(opCtx, fmt.Sprintf(
		m.driveBase+"/files/%s?fields=thumbnailLink,mimeType,trashed,name,parents",
		driveIDPath(driveID)))
	if err != nil {
		return nil, err
	}
	link, _ := meta["thumbnailLink"].(string)
	if link == "" {
		return nil, &api.DriverError{Code: 5, Message: "gdrive: no thumbnail available for " + p}
	}

	thumbURL := rewriteThumbnailSize(link, thumbnailBucket(sizePx))
	base, _ := url.Parse(m.driveBase)
	thumbURL, err = urlguard.Policy{
		Base:       base,
		Hosts:      thumbnailHosts,
		Subdomains: thumbnailSubdomains,
	}.Resolve(thumbURL)
	if err != nil {
		return nil, fmt.Errorf("gdrive: unsafe thumbnail URL: %w", err)
	}

	// CDN URL is pre-signed; no Authorization header. Use the wrapped
	// httpClient so bytes count toward per-mount stats.
	req, err := http.NewRequestWithContext(oplog.Background("get_thumbnail"), "GET", thumbURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body := bodylimit.Excerpt(resp.Body)
		return nil, fmt.Errorf("thumbnail HTTP %d: %s", resp.StatusCode, string(body))
	}
	return bodylimit.Read(resp.Body, bodylimit.Thumbnail)
}

// thumbnailBucket rounds sizePx up to the next power-of-two bucket
// (32, 64, 128, 256, 512, 1024, 2048). Any size works against
// Google's CDN, but bucketing improves cache locality across requests
// for slightly different sizes.
func thumbnailBucket(sizePx int) int {
	switch {
	case sizePx <= 32:
		return 32
	case sizePx <= 64:
		return 64
	case sizePx <= 128:
		return 128
	case sizePx <= 256:
		return 256
	case sizePx <= 512:
		return 512
	case sizePx <= 1024:
		return 1024
	default:
		return 2048
	}
}

// rewriteThumbnailSize replaces the trailing `=s<n>` (or `=s<n>-c`,
// etc.) on a Drive thumbnailLink with `=s<size>`. If the URL has no
// `=s` suffix, the suffix is appended via the long-form `?sz=s<n>`
// query parameter (`&sz=s<n>` if a query string is already present).
// Pure function — trivially testable without a fake HTTP server.
func rewriteThumbnailSize(link string, size int) string {
	idx := strings.LastIndex(link, "=s")
	if idx < 0 {
		sep := "?"
		if strings.Contains(link, "?") {
			sep = "&"
		}
		return fmt.Sprintf("%s%ssz=s%d", link, sep, size)
	}
	return fmt.Sprintf("%s=s%d", link[:idx], size)
}

// --- internal helpers ------------------------------------------------------

const folderMime = "application/vnd.google-apps.folder"

func exportMimeFor(mimeType string) string {
	switch mimeType {
	case "application/vnd.google-apps.spreadsheet":
		return "text/csv"
	case "application/vnd.google-apps.drawing":
		return "image/png"
	default:
		return "application/pdf"
	}
}

const pathCacheEntries = 4096
const pathCacheFieldBytes = 4096

func (m *gdriveMount) cachePut(path, id string) {
	if len(path) > pathCacheFieldBytes || len(id) > pathCacheFieldBytes {
		return
	}
	m.cacheMu.Lock()
	if _, exists := m.pathCache[path]; !exists && len(m.pathCache) >= pathCacheEntries {
		// Keep eviction independent of the number of paths visited. Root
		// aliases and the new insertion survive each cache rotation.
		m.pathCache = nil
	}
	if m.pathCache == nil {
		m.pathCache = map[string]string{"/": "root", "": "root"}
	}
	m.pathCache[strings.Clone(path)] = strings.Clone(id)
	m.cacheMu.Unlock()
}

func (m *gdriveMount) cacheGet(path string) (string, bool) {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	id, ok := m.pathCache[path]
	return id, ok
}

func (m *gdriveMount) cacheDelete(path string) {
	m.cacheMu.Lock()
	delete(m.pathCache, path)
	m.cacheMu.Unlock()
}

// cacheDeleteTree drops path and every path below it, so renaming, removing or
// replacing a folder cannot leave its old children resolved from the cache.
func (m *gdriveMount) cacheDeleteTree(path string) {
	p := fsutil.NormPath(path)
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	if p == "/" {
		for key := range m.pathCache {
			if key != "/" && key != "" {
				delete(m.pathCache, key)
			}
		}
		return
	}
	prefix := p + "/"
	for key := range m.pathCache {
		if key == p || strings.HasPrefix(key, prefix) {
			delete(m.pathCache, key)
		}
	}
}

func (m *gdriveMount) validateToken() error {
	m.tokenMu.Lock()
	tok := m.accessToken
	m.tokenMu.Unlock()

	req, _ := http.NewRequestWithContext(oplog.Background("mount"), "GET",
		m.tokenInfoURL+"?access_token="+url.QueryEscape(tok), nil)
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("token invalid (HTTP %d)", resp.StatusCode)
	}
	return nil
}

// doRefresh gets a new access token, and logs how that ended.
func (m *gdriveMount) doRefresh(ctx context.Context) error {
	status, err := m.requestToken()
	m.log.TokenRefresh(oplog.Op(ctx), status, err)
	return err
}

// requestToken gets a new access token. status is that of an answer that
// refused one.
func (m *gdriveMount) requestToken() (status int, err error) {
	data := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {m.refreshToken},
		"client_id":     {m.clientID},
		"client_secret": {m.clientSecret},
	}
	resp, err := m.httpClient.PostForm(m.tokenURL, data)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, err := bodylimit.Read(resp.Body, bodylimit.Diagnostic)
	if err != nil {
		return 0, err
	}
	accessToken, err := parseTokenResponse(resp.StatusCode, body)
	if err != nil {
		return resp.StatusCode, err
	}
	if accessToken == "" {
		return 0, errors.New("token refresh returned empty access_token")
	}
	m.tokenMu.Lock()
	m.accessToken = accessToken
	m.tokenMu.Unlock()
	return 0, nil
}

// parseTokenResponse is the pure kernel of doRefresh: given the HTTP
// status and raw body from Google's /token endpoint, it returns either
// the access_token string or a formatted error. Broken out so the
// success path (JSON decode) and failure path (status + body format)
// can be tested directly without spinning up an httptest OAuth server.
//
// Wire spec:
//
//	200 + body with {"access_token": "..."} → returns the token
//	non-200 + JSON {"error":"invalid_grant"} → error prefixed
//	                                            "oauth_reauth_required: …" so
//	                                            the host-side supervisor can
//	                                            trigger an auto re-auth flow.
//	non-200 (other)                           → error "refresh HTTP <code>: <body>"
//	200 + malformed JSON                      → JSON decode error
//	200 + valid JSON but empty access_token   → returns "" and nil
//	                                             (requestToken refuses it)
//
// The reauth detection inspects the structured `error` field only; a
// substring match would false-positive when "invalid_grant" appears
// inside `error_description` (e.g. an `invalid_client` response whose
// description happens to mention the token).
func parseTokenResponse(status int, body []byte) (string, error) {
	if status != 200 {
		var oerr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &oerr) == nil && oerr.Error == "invalid_grant" {
			return "", fmt.Errorf("oauth_reauth_required: refresh HTTP %d: %s", status, string(body))
		}
		return "", fmt.Errorf("refresh HTTP %d: %s", status, string(body))
	}
	var result struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", err
	}
	return result.AccessToken, nil
}

func (m *gdriveMount) authHeader() string {
	m.tokenMu.Lock()
	tok := m.accessToken
	m.tokenMu.Unlock()
	return "Bearer " + tok
}

// shouldRefreshAndRetry is the pure predicate for "does this response
// warrant a token refresh + single retry?". Today only 401 qualifies —
// broken out so the four API helpers (apiRawGET / apiGET / apiJSON /
// apiDELETE) share the same decision instead of each open-coding it.
func shouldRefreshAndRetry(status int) bool {
	return status == 401
}

// formatAPIError is the pure formatter for non-2xx Google Drive API
// responses. Called after the 401 retry dance is over, so a 401 here
// means "even after refresh the request still failed", not "needs
// refresh". Shape matches the prior inline fmt.Errorf so no caller
// sees a different error string.
func formatAPIError(status int, body []byte) error {
	return newAPIError("API", status, body)
}

// apiRawGET issues an authorized GET and returns the raw response. The
// caller owns resp.Body. Retries once on 401 after refreshing the token.
func (m *gdriveMount) apiRawGET(ctx context.Context, urlStr string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", urlStr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", m.authHeader())

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if shouldRefreshAndRetry(resp.StatusCode) {
		resp.Body.Close()
		if err := m.doRefresh(ctx); err != nil {
			return nil, fmt.Errorf("401 and refresh failed: %w", err)
		}
		m.log.Retry(oplog.Op(ctx), 1, http.StatusUnauthorized, nil, 0)
		req2, _ := http.NewRequestWithContext(ctx, "GET", urlStr, nil)
		req2.Header.Set("Authorization", m.authHeader())
		resp, err = m.httpClient.Do(req2)
		if err != nil {
			return nil, err
		}
	}
	if resp.StatusCode >= 400 {
		body := bodylimit.Excerpt(resp.Body)
		resp.Body.Close()
		return nil, formatAPIError(resp.StatusCode, body)
	}
	return resp, nil
}

// apiRawGETRange issues an authorized GET with a Range header.
func (m *gdriveMount) apiRawGETRange(ctx context.Context, urlStr string, start, end int64) (*http.Response, error) {
	do := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, "GET", urlStr, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", m.authHeader())
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		return m.httpClient.Do(req)
	}
	resp, err := do()
	if err != nil {
		return nil, err
	}
	if shouldRefreshAndRetry(resp.StatusCode) {
		resp.Body.Close()
		if err := m.doRefresh(ctx); err != nil {
			return nil, fmt.Errorf("401 and refresh failed: %w", err)
		}
		m.log.Retry(oplog.Op(ctx), 1, http.StatusUnauthorized, nil, 0)
		resp, err = do()
		if err != nil {
			return nil, err
		}
	}
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return resp, nil
	}
	if resp.StatusCode >= 400 {
		body := bodylimit.Excerpt(resp.Body)
		resp.Body.Close()
		return nil, formatAPIError(resp.StatusCode, body)
	}
	return resp, nil
}

// apiGET issues an authorized GET and decodes a JSON object response.
func (m *gdriveMount) apiGET(ctx context.Context, urlStr string) (map[string]interface{}, error) {
	resp, err := m.apiRawGET(ctx, urlStr)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var result map[string]interface{}
	err = json.NewDecoder(bodylimit.MetadataReader(resp.Body)).Decode(&result)
	return result, err
}

// apiJSON issues an authorized JSON-body request (POST/PATCH) and decodes
// the JSON response. Retries once on 401 after refreshing the token.
func (m *gdriveMount) apiJSON(ctx context.Context, method, urlStr string, body []byte) (map[string]interface{}, error) {
	do := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, urlStr, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", m.authHeader())
		req.Header.Set("Content-Type", "application/json")
		return m.httpClient.Do(req)
	}

	resp, err := do()
	if err != nil {
		return nil, err
	}
	if shouldRefreshAndRetry(resp.StatusCode) {
		resp.Body.Close()
		if err := m.doRefresh(ctx); err != nil {
			return nil, fmt.Errorf("401 and refresh failed: %w", err)
		}
		m.log.Retry(oplog.Op(ctx), 1, http.StatusUnauthorized, nil, 0)
		resp, err = do()
		if err != nil {
			return nil, err
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b := bodylimit.Excerpt(resp.Body)
		return nil, formatAPIError(resp.StatusCode, b)
	}

	var result map[string]interface{}
	if resp.ContentLength == 0 {
		return result, nil
	}
	err = json.NewDecoder(bodylimit.MetadataReader(resp.Body)).Decode(&result)
	return result, err
}

// apiDELETE issues an authorized DELETE. Retries once on 401.
func (m *gdriveMount) apiDELETE(ctx context.Context, urlStr string) error {
	do := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, "DELETE", urlStr, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", m.authHeader())
		return m.httpClient.Do(req)
	}

	resp, err := do()
	if err != nil {
		return err
	}
	if shouldRefreshAndRetry(resp.StatusCode) {
		resp.Body.Close()
		if err := m.doRefresh(ctx); err != nil {
			return fmt.Errorf("401 and refresh failed: %w", err)
		}
		m.log.Retry(oplog.Op(ctx), 1, http.StatusUnauthorized, nil, 0)
		resp, err = do()
		if err != nil {
			return err
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 && resp.StatusCode != 204 {
		body := bodylimit.Excerpt(resp.Body)
		return formatAPIError(resp.StatusCode, body)
	}
	return nil
}

// uploadFile performs a multipart upload, replacing an existing file at
// the same path if one exists, otherwise creating a new one.
func (m *gdriveMount) uploadFile(ctx context.Context, path string, data *io.SectionReader) error {
	p := fsutil.NormPath(path)

	// Only a lookup that finds nothing means a new file. Drive allows several
	// files of one name, so creating one after any other failure could leave a
	// duplicate beside the file the caller meant to replace.
	existingID, err := m.resolvePath(ctx, p)
	if err != nil && !errors.Is(err, api.ErrNotFound) {
		return err
	}

	parent, name := splitParent(p)
	parentID, err := m.resolvePath(ctx, parent)
	if err != nil {
		return err
	}

	var meta map[string]interface{}
	var urlStr, method string
	if existingID != "" {
		meta = map[string]interface{}{"name": name}
		urlStr = fmt.Sprintf(
			m.uploadBase+"/files/%s?uploadType=multipart&fields=id",
			driveIDPath(existingID))
		method = "PATCH"
	} else {
		meta = map[string]interface{}{"name": name, "parents": []string{parentID}}
		urlStr = m.uploadBase + "/files?uploadType=multipart&fields=id"
		method = "POST"
	}

	metaJSON, _ := json.Marshal(meta)

	const boundary = "gdrive-boundary-7e9d4c2a"
	prefix := fmt.Sprintf("--%s\r\nContent-Type: application/json; charset=UTF-8\r\n\r\n%s\r\n", boundary, metaJSON) +
		fmt.Sprintf("--%s\r\nContent-Type: application/octet-stream\r\n\r\n", boundary)
	suffix := fmt.Sprintf("\r\n--%s--\r\n", boundary)
	newBody := func() (io.ReadCloser, error) {
		payload := io.NewSectionReader(data, 0, data.Size())
		return io.NopCloser(io.MultiReader(strings.NewReader(prefix), payload, strings.NewReader(suffix))), nil
	}

	do := func() (*http.Response, error) {
		body, _ := newBody()
		req, err := http.NewRequestWithContext(ctx, method, urlStr, body)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", m.authHeader())
		req.ContentLength = int64(len(prefix)+len(suffix)) + data.Size()
		req.GetBody = newBody
		req.Header.Set("Content-Type", "multipart/related; boundary="+boundary)
		return m.httpClient.Do(req)
	}

	resp, err := do()
	if err != nil {
		return err
	}
	if shouldRefreshAndRetry(resp.StatusCode) {
		resp.Body.Close()
		if err := m.doRefresh(ctx); err != nil {
			return fmt.Errorf("401 and refresh failed: %w", err)
		}
		m.log.Retry(oplog.Op(ctx), 1, http.StatusUnauthorized, nil, 0)
		resp, err = do()
		if err != nil {
			return err
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b := bodylimit.Excerpt(resp.Body)
		// uploadFile keeps its own "upload HTTP ..." prefix rather than
		// the generic "API HTTP ..." — callers distinguish upload
		// failures from plain API failures by the string.
		return newAPIError("upload", resp.StatusCode, b)
	}

	var result struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(bodylimit.MetadataReader(resp.Body)).Decode(&result)
	if result.ID != "" {
		m.cachePut(p, result.ID)
	}
	return nil
}

// queryEscaper escapes a value for a quoted string in a Drive search query.
var queryEscaper = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

// driveIDPath escapes a Drive file ID for use as one URL path segment.
func driveIDPath(id string) string { return url.PathEscape(id) }

// resolvePath walks the path segment-by-segment, consulting the cache
// and falling back to Drive queries by (parent, name).
func (m *gdriveMount) resolvePath(ctx context.Context, path string) (string, error) {
	p := fsutil.NormPath(path)
	if p == "/" || p == "" {
		return "root", nil
	}

	components := strings.Split(strings.TrimPrefix(p, "/"), "/")
	currentID := "root"
	builtPath := ""

	for _, comp := range components {
		builtPath += "/" + comp
		if cached, ok := m.cacheGet(builtPath); ok {
			fits, err := m.cachedIDFits(ctx, builtPath, cached, currentID)
			if err != nil {
				return "", err
			}
			if fits {
				currentID = cached
				continue
			}
			m.cacheDeleteTree(builtPath)
		}

		query := fmt.Sprintf("'%s' in parents and name = '%s' and trashed = false", queryEscaper.Replace(currentID), queryEscaper.Replace(comp))
		urlStr := fmt.Sprintf(
			m.driveBase+"/files?q=%s&fields=files(id)&pageSize=1",
			url.QueryEscape(query))

		result, err := m.apiGET(ctx, urlStr)
		if err != nil {
			return "", err
		}
		filesArr, _ := result["files"].([]interface{})
		if len(filesArr) == 0 {
			return "", fmt.Errorf("%w: %s", api.ErrNotFound, builtPath)
		}
		obj, _ := filesArr[0].(map[string]interface{})
		childID, _ := obj["id"].(string)
		if childID == "" {
			return "", fmt.Errorf("no id for %s", builtPath)
		}

		m.cachePut(builtPath, childID)
		currentID = childID
	}

	return currentID, nil
}

func splitParent(path string) (parent, name string) {
	p := fsutil.NormPath(path)
	if p == "/" {
		return "/", ""
	}
	idx := strings.LastIndex(p, "/")
	if idx <= 0 {
		return "/", p[1:]
	}
	return p[:idx], p[idx+1:]
}

func strOrDefault(v interface{}, def string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return def
}

// Context-aware api.Driver methods; each delegates the blocking call and
// returns as soon as the context is cancelled.

func (d *GDriveDriver) Mount(ctx context.Context, config map[string]string) error {
	log := oplog.New(ctx, "gdrive")
	defer log.Time("mount")()
	return d.observed.Mount(ctx, func() error { return d.mount(config, log) })
}

func (d *GDriveDriver) Unmount(ctx context.Context) error {
	defer d.log.Load().Time("unmount")()
	return d.observed.Unmount(ctx, func() error { return d.unmount() })
}

func (d *GDriveDriver) Stat(ctx context.Context, path string) (api.FileInfo, error) {
	defer d.log.Load().Time("stat")()
	return observe.Await(ctx, &d.observed, "stat", path, func() (api.FileInfo, error) { return d.stat(path) })
}

func (d *GDriveDriver) ListDir(ctx context.Context, path string) ([]api.FileInfo, error) {
	return observe.Await(ctx, &d.observed, "list_dir", path, func() ([]api.FileInfo, error) { return d.listdir(path) })
}

func (d *GDriveDriver) OpenFile(ctx context.Context, path string) (io.ReadCloser, error) {
	defer d.log.Load().Time("open_file")()
	return observe.Open(ctx, &d.observed, path, func() (io.ReadCloser, error) { return d.openfile(path) })
}

func (d *GDriveDriver) CreateFile(ctx context.Context, path string) (io.WriteCloser, error) {
	defer d.log.Load().Time("create_file")()
	return observe.Create(ctx, &d.observed, "create_file", path, func() (io.WriteCloser, error) { return d.createfile(path) })
}

func (d *GDriveDriver) Mkdir(ctx context.Context, path string) error {
	defer d.log.Load().Time("mkdir")()
	return observe.AwaitErr(ctx, &d.observed, "mkdir", path, func() error { return d.mkdir(path) })
}

func (d *GDriveDriver) Remove(ctx context.Context, path string) error {
	defer d.log.Load().Time("remove")()
	return observe.AwaitErr(ctx, &d.observed, "remove", path, func() error { return d.remove(path) })
}

func (d *GDriveDriver) Rename(ctx context.Context, oldPath, newPath string) error {
	defer d.log.Load().Time("rename")()
	return observe.AwaitErr(ctx, &d.observed, "rename", oldPath, func() error { return d.rename(oldPath, newPath) })
}

func (d *GDriveDriver) GetThumbnail(ctx context.Context, path string, sizePx int) ([]byte, error) {
	defer d.log.Load().Time("get_thumbnail")()
	return observe.Await(ctx, &d.observed, "get_thumbnail", path, func() ([]byte, error) { return d.getthumbnail(path, sizePx) })
}
