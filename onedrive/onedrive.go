// onedrive/onedrive.go - OneDrive filesystem driver (Microsoft Graph v1.0)
//
// Authentication: OAuth2 refresh-token flow against the Microsoft identity
// platform. Callers supply client_id, client_secret, and a refresh_token
// obtained out-of-band. Access tokens are refreshed proactively based on
// the expires_in field and reactively on HTTP 401.
//
// Addressing: Graph supports native path addressing, so there is no
// path -> item-ID cache. All endpoints are built from the user-facing
// path directly.
//
// Uploads: bounded memory. Small writes stay in a 4 MiB buffer and ship
// via a single PUT. Writes that exceed the cap spill to a temp file, then
// stream back up through a Graph upload session in 10 MiB chunks, which
// is a valid multiple of the required 320 KiB alignment.
//
// Downloads: stream directly from resp.Body — the caller owns the close.

package onedrive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/antimatter-studios/go-networkfs/pkg/fsutil"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/antimatter-studios/go-networkfs/internal/bodylimit"
	"github.com/antimatter-studios/go-networkfs/internal/mountslot"
	"github.com/antimatter-studios/go-networkfs/internal/observe"
	"github.com/antimatter-studios/go-networkfs/internal/oplog"
	"github.com/antimatter-studios/go-networkfs/internal/urlguard"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

const DriverTypeID = 8

func init() {
	api.RegisterDriver(DriverTypeID, func() api.Driver {
		return &OneDriveDriver{}
	})
}

const (
	graphBase    = "https://graph.microsoft.com/v1.0"
	tokenURL     = "https://login.microsoftonline.com/common/oauth2/v2.0/token"
	uploadMemCap = 4 * 1024 * 1024  // fits Graph's "small upload" ceiling
	chunkSize    = 10 * 1024 * 1024 // multiple of 320 KiB, well under 60 MiB cap
	maxRetries   = 3
)

// Response-supplied URLs are only followed on these Microsoft-owned hosts,
// besides the mount's own configured origin. Graph pagination links carry the
// Bearer token, so they are limited to the Graph hosts; upload sessions and
// thumbnail links are served from the OneDrive/SharePoint storage hosts.
var (
	graphAPIHosts      = []string{"graph.microsoft.com", "graph.microsoft.us", "dod-graph.microsoft.us", "graph.microsoft.de", "microsoftgraph.chinacloudapi.cn"}
	oneDriveHosts      = []string{"graph.microsoft.com", "api.onedrive.com"}
	oneDriveSubdomains = []string{"sharepoint.com", "1drv.com", "onedrive.live.com", "onedrive.com", "microsoftpersonalcontent.com"}
)

type OneDriveDriver struct {
	// log is the current mount's (api.WithLogger).
	log atomic.Pointer[oplog.Log]
	// observed is the current mount's observer (api.WithObserver).
	observed observe.Slot
	mounts   mountslot.Slot[*onedriveMount]
	// refreshToken is the newest refresh token of the current or last mount,
	// so the host can read back a token Microsoft rotated.
	refreshToken atomic.Pointer[refreshTokenCell]
}

// refreshTokenCell holds one session's refresh token, which Microsoft may
// rotate on every refresh. The cell outlives the mount so a host can still
// read the last rotated token after Unmount.
type refreshTokenCell struct {
	mu    sync.Mutex
	token string
}

func (c *refreshTokenCell) get() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

func (c *refreshTokenCell) set(token string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.token = token
	c.mu.Unlock()
}

// onedriveMount is one mount. A call reads the driver's current mount once and stays on
// it, and an upload stays on it until it is closed.
type onedriveMount struct {
	log          *oplog.Log
	clientID     string
	clientSecret string
	refreshToken *refreshTokenCell

	refreshMu sync.Mutex
	tokenMu   sync.Mutex
	// accessToken and expiresAt are guarded by tokenMu.
	accessToken string
	expiresAt   time.Time

	httpClient *http.Client
	// pool holds the mount's connections, below everything in httpClient.
	pool *mountslot.Transport
	// Endpoints, per driver rather than per package, so one mount can be
	// pointed at a substitute without moving every other mount with it.
	graphBase string
	tokenURL  string
}

func (d *OneDriveDriver) Name() string { return "onedrive" }

// Stats implements api.StatsProvider so the MountManager can hand
// our transport counters back through the C ABI.
func (d *OneDriveDriver) Stats() *api.MountStats { return d.mounts.Stats() }

// RefreshToken implements api.RefreshTokenProvider: the newest refresh token
// Microsoft issued for this driver's current or last mount, including one
// rotated during the mount. It remains readable after Unmount so a host can
// persist it and mount again with it.
func (d *OneDriveDriver) RefreshToken() string {
	var token string
	_ = observe.Do(&d.observed, "refresh_token", "", func() error {
		token = d.refreshToken.Load().get()
		return nil
	})
	return token
}

// base and tokenEndpoint return the endpoints this driver was mounted with,
// falling back to the live service so a zero-value driver still builds sane
// URLs.
func (m *onedriveMount) base() string {
	if m.graphBase != "" {
		return m.graphBase
	}
	return graphBase
}

func (m *onedriveMount) tokenEndpoint() string {
	if m.tokenURL != "" {
		return m.tokenURL
	}
	return tokenURL
}

func (m *onedriveMount) responseURLPolicy(hosts, subdomains []string) urlguard.Policy {
	base, _ := url.Parse(m.base())
	return urlguard.Policy{Base: base, Hosts: hosts, Subdomains: subdomains}
}

// guardBearerURL validates a URL before an authenticated Graph request, so
// the Bearer token is never attached to an untrusted origin.
func (m *onedriveMount) guardBearerURL(raw string) (string, error) {
	u, err := m.responseURLPolicy(graphAPIHosts, nil).Resolve(raw)
	if err != nil {
		return "", fmt.Errorf("onedrive: unsafe API URL: %w", err)
	}
	return u, nil
}

// guardContentURL validates a pre-signed upload or thumbnail URL before the
// driver sends content to it or fetches it.
func (m *onedriveMount) guardContentURL(raw string) (string, error) {
	u, err := m.responseURLPolicy(oneDriveHosts, oneDriveSubdomains).Resolve(raw)
	if err != nil {
		return "", fmt.Errorf("onedrive: unsafe content URL: %w", err)
	}
	return u, nil
}

// CheckConfig implements api.ConfigChecker.
func (d *OneDriveDriver) CheckConfig(config map[string]string) error {
	if config["client_id"] == "" || config["refresh_token"] == "" {
		return &api.DriverError{Code: 10, Message: "onedrive: client_id and refresh_token are required"}
	}
	return nil
}

// Mount validates config and obtains an initial access token.
//
// Config keys:
//
//	client_id      - Azure app registration client ID (required)
//	client_secret  - client secret; empty for PKCE public clients (optional)
//	refresh_token  - long-lived refresh token from offline_access scope (required)
func (d *OneDriveDriver) mount(config map[string]string, log *oplog.Log) error {
	if err := d.CheckConfig(config); err != nil {
		return err
	}
	// The current mount stays as it is until this one has its token.
	next := &onedriveMount{log: log, pool: mountslot.NewTransport()}
	published := false
	defer func() {
		if !published {
			next.pool.Retire()
		}
	}()

	next.clientID = config["client_id"]
	next.clientSecret = config["client_secret"]
	next.refreshToken = &refreshTokenCell{token: config["refresh_token"]}

	stats := &api.MountStats{}
	next.httpClient = api.WrapHTTPClient(&http.Client{Transport: next.pool, Timeout: 60 * time.Second}, stats)

	// api_base_url points every request at a substitute for the live service,
	// which is what lets the driver be tested, or run against a mock, without
	// Microsoft. Left unset, the accessors fall back to the live endpoints.
	if base := strings.TrimRight(config["api_base_url"], "/"); base != "" {
		next.graphBase = base + "/v1.0"
		next.tokenURL = base + "/token"
	}
	if err := next.refresh(oplog.Background("mount")); err != nil {
		return &api.DriverError{Code: 12, Message: "onedrive: initial token refresh failed: " + err.Error()}
	}
	published = true
	d.mounts.Replace(next, stats, nil, next.pool.Retire)
	d.refreshToken.Store(next.refreshToken)
	d.log.Store(log)
	return nil
}

// Unmount closes the mount's idle connections, and the others as their
// requests finish.
func (d *OneDriveDriver) unmount() error {
	return d.mounts.Clear()
}

func (d *OneDriveDriver) stat(path string) (api.FileInfo, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.FileInfo{}, api.ErrNotConnected
	}
	defer release()
	p := fsutil.NormPath(path)
	resp, err := m.do(oplog.Background("stat"), "GET", m.itemURL(p, ""), nil, nil)
	if err != nil {
		return api.FileInfo{}, err
	}
	defer resp.Body.Close()
	var item driveItem
	if err := json.NewDecoder(bodylimit.MetadataReader(resp.Body)).Decode(&item); err != nil {
		return api.FileInfo{}, err
	}
	return item.toFileInfo(p), nil
}

func (d *OneDriveDriver) listdir(path string) ([]api.FileInfo, error) {
	return api.CollectDir(func(yield func(api.FileInfo) error) error {
		return d.listDirFunc(context.Background(), path, yield)
	})
}

// ListDirFunc implements api.DirStreamer.
func (d *OneDriveDriver) ListDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
	return observe.List(&d.observed, path, yield, func(yield func(api.FileInfo) error) error {
		return d.listDirFunc(ctx, path, yield)
	})
}

func (d *OneDriveDriver) listDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
	done, yield := d.log.Load().TimeListing(yield)
	defer done()
	ctx = oplog.WithOp(ctx, "list_dir")
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()
	p := fsutil.NormPath(path)
	next := m.itemURL(p, "/children") + "?$top=1000"

	for next != "" {
		if err := ctx.Err(); err != nil {
			return err
		}
		resp, err := m.do(ctx, "GET", next, nil, nil)
		if err != nil {
			return err
		}
		var page struct {
			Value    []driveItem `json:"value"`
			NextLink string      `json:"@odata.nextLink"`
		}
		err = json.NewDecoder(bodylimit.MetadataReader(resp.Body)).Decode(&page)
		resp.Body.Close()
		if err != nil {
			return err
		}
		for i := range page.Value {
			child := &page.Value[i]
			childPath := joinPath(p, child.Name)
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := yield(child.toFileInfo(childPath)); err != nil {
				return err
			}
		}
		if page.NextLink == "" {
			next = ""
			continue
		}
		nextURL, err := m.guardBearerURL(page.NextLink)
		if err != nil {
			return fmt.Errorf("onedrive: listing %s: %w", p, err)
		}
		if nextURL == next {
			return fmt.Errorf("onedrive: listing %s repeats its next link", p)
		}
		next = nextURL
	}
	return nil
}

// OpenFile streams the file contents. The Graph /content endpoint responds
// with a 302 redirect to a pre-signed download URL; http.Client follows it
// automatically. The returned body belongs to the caller.
func (d *OneDriveDriver) openfile(path string) (io.ReadCloser, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()
	resp, err := m.do(oplog.Background("open_file"), "GET", m.itemURL(fsutil.NormPath(path), "/content"), nil, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (d *OneDriveDriver) createfile(path string) (io.WriteCloser, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()
	return &uploadWriter{mount: m, path: fsutil.NormPath(path)}, nil
}

func (d *OneDriveDriver) mkdir(path string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()
	p := fsutil.NormPath(path)
	parent, name := splitParent(p)
	body, _ := json.Marshal(map[string]interface{}{
		"name":                              name,
		"folder":                            struct{}{},
		"@microsoft.graph.conflictBehavior": "fail",
	})
	resp, err := m.do(oplog.Background("mkdir"), "POST", m.itemURL(parent, "/children"),
		bytes.NewReader(body), jsonHeader)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func (d *OneDriveDriver) remove(path string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()
	resp, err := m.do(oplog.Background("remove"), "DELETE", m.itemURL(fsutil.NormPath(path), ""), nil, nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// Rename handles both in-place renames and cross-folder moves via a single
// PATCH. When the parent folder changes, parentReference.path is included.
func (d *OneDriveDriver) rename(oldPath, newPath string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()
	op := fsutil.NormPath(oldPath)
	np := fsutil.NormPath(newPath)
	oldParent, _ := splitParent(op)
	newParent, newName := splitParent(np)

	payload := map[string]interface{}{"name": newName}
	if oldParent != newParent {
		payload["parentReference"] = map[string]interface{}{
			"path": "/drive/root" + graphPath(newParent),
		}
	}
	body, _ := json.Marshal(payload)
	resp, err := m.do(oplog.Background("rename"), "PATCH", m.itemURL(op, ""),
		bytes.NewReader(body), jsonHeader)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// GetThumbnail implements api.Thumbnailer using the Graph
// /thumbnails endpoint. Two-step flow:
//
//  1. GET /me/drive/root:/path:/thumbnails — returns one ThumbnailSet
//     per item with `small`/`medium`/`large` URL fields. Each URL is a
//     short-lived signed CDN link.
//  2. GET the chosen size's URL with no Authorization header.
//
// We pick the standard bucket (small ~96, medium ~176, large ~800)
// closest to but >= sizePx. Returns a clear error when the item has no
// thumbnails (folder, freshly uploaded, or non-previewable type).
func (d *OneDriveDriver) getthumbnail(path string, sizePx int) ([]byte, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()
	p := fsutil.NormPath(path)
	resp, err := m.do(oplog.Background("get_thumbnail"), "GET", m.itemURL(p, "/thumbnails"), nil, nil)
	if err != nil {
		return nil, err
	}
	var page struct {
		Value []map[string]thumbnailEntry `json:"value"`
	}
	err = json.NewDecoder(bodylimit.MetadataReader(resp.Body)).Decode(&page)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if len(page.Value) == 0 {
		return nil, &api.DriverError{Code: 5, Message: "onedrive: no thumbnail available for " + path}
	}
	bucket := thumbnailBucket(sizePx)
	thumbURL, ok := pickThumbnailURL(page.Value[0], bucket)
	if !ok || thumbURL == "" {
		return nil, &api.DriverError{Code: 5, Message: "onedrive: no thumbnail bucket available for " + path}
	}
	thumbURL, err = m.guardContentURL(thumbURL)
	if err != nil {
		return nil, err
	}

	// CDN URL is pre-signed; no Authorization header. Use the wrapped
	// httpClient so bytes count toward per-mount stats.
	req, err := http.NewRequestWithContext(oplog.Background("get_thumbnail"), "GET", thumbURL, nil)
	if err != nil {
		return nil, err
	}
	tresp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer tresp.Body.Close()
	if tresp.StatusCode >= 400 {
		b := bodylimit.Excerpt(tresp.Body)
		return nil, fmt.Errorf("onedrive: thumbnail HTTP %d: %s", tresp.StatusCode, strings.TrimSpace(string(b)))
	}
	return bodylimit.Read(tresp.Body, bodylimit.Thumbnail)
}

// thumbnailBucket maps a requested long-edge size to the standard
// Graph thumbnail bucket name. Graph offers `small` (~96), `medium`
// (~176), and `large` (~800) by default.
func thumbnailBucket(sizePx int) string {
	switch {
	case sizePx <= 96:
		return "small"
	case sizePx <= 176:
		return "medium"
	default:
		return "large"
	}
}

// thumbnailEntry is one (size -> {url,width,height}) entry inside a
// Graph ThumbnailSet. Hoisted to a named type so GetThumbnail and
// pickThumbnailURL share the same shape without redeclaring it.
type thumbnailEntry struct {
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// pickThumbnailURL extracts the URL for the requested bucket from a
// ThumbnailSet. If the requested bucket is missing it falls back to
// other present buckets per fallbackOrder, mirroring how clients
// typically handle partial sets.
func pickThumbnailURL(set map[string]thumbnailEntry, bucket string) (string, bool) {
	if e, ok := set[bucket]; ok && e.URL != "" {
		return e.URL, true
	}
	for _, name := range fallbackOrder(bucket) {
		if e, ok := set[name]; ok && e.URL != "" {
			return e.URL, true
		}
	}
	return "", false
}

// fallbackOrder returns the bucket-preference list to try when the
// requested bucket is absent. Prefer larger buckets first (better to
// downscale than upscale).
func fallbackOrder(bucket string) []string {
	switch bucket {
	case "small":
		return []string{"medium", "large"}
	case "medium":
		return []string{"large", "small"}
	default: // large
		return []string{"medium", "small"}
	}
}

// --- driveItem ------------------------------------------------------------

type driveItem struct {
	Name                 string `json:"name"`
	Size                 int64  `json:"size"`
	LastModifiedDateTime string `json:"lastModifiedDateTime"`
	Folder               *struct {
		ChildCount int `json:"childCount"`
	} `json:"folder,omitempty"`
	File *struct {
		MimeType string `json:"mimeType"`
	} `json:"file,omitempty"`
}

func (it *driveItem) toFileInfo(path string) api.FileInfo {
	fi := api.FileInfo{
		Name:  it.Name,
		Path:  path,
		IsDir: it.Folder != nil,
		Size:  it.Size,
	}
	if fi.IsDir {
		fi.Size = 0
	}
	if t, err := time.Parse(time.RFC3339, it.LastModifiedDateTime); err == nil {
		fi.ModTime = t.Unix()
	}
	return fi
}

// --- uploadWriter ---------------------------------------------------------

// uploadWriter buffers up to uploadMemCap bytes in memory. Once that cap
// is exceeded it spills to a temp file and, on Close, ships the data via
// a Graph upload session. This keeps tiny writes fast and arbitrarily
// large writes memory-safe.
type uploadWriter struct {
	mount *onedriveMount
	path  string

	buf    bytes.Buffer
	temp   *os.File
	tempSz int64

	closed bool
	err    error
}

func (w *uploadWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, fmt.Errorf("onedrive: write on closed writer")
	}
	if w.err != nil {
		return 0, w.err
	}
	if w.temp != nil {
		n, err := w.temp.Write(p)
		w.tempSz += int64(n)
		return n, err
	}
	if w.buf.Len()+len(p) <= uploadMemCap {
		return w.buf.Write(p)
	}
	// Spill: flush in-memory buffer to a new temp file, then continue to disk.
	tmp, err := os.CreateTemp("", "onedrive-upload-*")
	if err != nil {
		w.err = err
		return 0, err
	}
	if _, err := tmp.Write(w.buf.Bytes()); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		w.err = err
		return 0, err
	}
	w.tempSz = int64(w.buf.Len())
	w.buf.Reset()
	w.temp = tmp
	n, err := w.temp.Write(p)
	w.tempSz += int64(n)
	return n, err
}

func (w *uploadWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	if w.err != nil {
		w.cleanupTemp()
		return w.err
	}
	defer w.cleanupTemp()

	if w.temp == nil {
		return w.mount.putSmall(oplog.Background("create_file"), w.path, w.buf.Bytes())
	}
	if _, err := w.temp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return w.mount.uploadSession(oplog.Background("create_file"), w.path, w.temp, w.tempSz)
}

// Abort implements api.Aborter: the staged upload is dropped before any of it
// is sent.
func (w *uploadWriter) Abort() error {
	w.closed = true
	w.buf = bytes.Buffer{}
	w.cleanupTemp()
	return nil
}

func (w *uploadWriter) cleanupTemp() {
	if w.temp != nil {
		name := w.temp.Name()
		w.temp.Close()
		os.Remove(name)
		w.temp = nil
	}
}

// putSmall uploads <= uploadMemCap bytes in a single PUT. Graph supports
// up to ~4 MiB via this endpoint; beyond that an upload session is required.
func (m *onedriveMount) putSmall(ctx context.Context, path string, data []byte) error {
	u := m.itemURL(path, "/content")
	resp, err := m.do(ctx, "PUT", u, bytes.NewReader(data), http.Header{
		"Content-Type": {"application/octet-stream"},
	})
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// uploadSession streams a known-length body through a Graph upload session.
// Chunks are chunkSize bytes except the final one, which may be smaller.
// A single reusable buffer is held for the duration of the upload.
func (m *onedriveMount) uploadSession(ctx context.Context, path string, body io.Reader, total int64) error {
	sessionBody, _ := json.Marshal(map[string]interface{}{
		"item": map[string]interface{}{
			"@microsoft.graph.conflictBehavior": "replace",
		},
	})
	resp, err := m.do(ctx, "POST", m.itemURL(path, "/createUploadSession"),
		bytes.NewReader(sessionBody), jsonHeader)
	if err != nil {
		return err
	}
	var session struct {
		UploadURL string `json:"uploadUrl"`
	}
	err = json.NewDecoder(bodylimit.MetadataReader(resp.Body)).Decode(&session)
	resp.Body.Close()
	if err != nil {
		return err
	}
	if session.UploadURL == "" {
		return fmt.Errorf("onedrive: upload session missing uploadUrl")
	}
	uploadURL, err := m.guardContentURL(session.UploadURL)
	if err != nil {
		return err
	}

	buf := make([]byte, chunkSize)
	var sent int64
	for sent < total {
		want := int64(chunkSize)
		if remaining := total - sent; remaining < want {
			want = remaining
		}
		if _, err := io.ReadFull(body, buf[:want]); err != nil {
			m.cancelUploadSession(uploadURL)
			return err
		}
		if err := m.putChunk(ctx, uploadURL, buf[:want], sent, total); err != nil {
			m.cancelUploadSession(uploadURL)
			return err
		}
		sent += want
	}
	return nil
}

// putChunk uploads a single chunk with a bytes a-b/total Content-Range header.
// Chunk uploads go directly to the Azure-backed uploadUrl, not the Graph API,
// so they must NOT carry an Authorization header.
func (m *onedriveMount) putChunk(ctx context.Context, uploadURL string, chunk []byte, start, total int64) error {
	end := start + int64(len(chunk)) - 1
	for attempt := 0; attempt <= maxRetries; attempt++ {
		req, err := http.NewRequestWithContext(ctx, "PUT", uploadURL, bytes.NewReader(chunk))
		if err != nil {
			return err
		}
		req.ContentLength = int64(len(chunk))
		req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		req.Header.Set("Content-Type", "application/octet-stream")

		resp, err := m.httpClient.Do(req)
		if err != nil {
			if attempt < maxRetries {
				m.waitToRetry(ctx, attempt, nil, err)
				continue
			}
			return err
		}
		status := resp.StatusCode
		if status == 200 || status == 201 || status == 202 {
			resp.Body.Close()
			return nil
		}
		if shouldRetry(status) && attempt < maxRetries {
			m.waitToRetry(ctx, attempt, resp, nil)
			resp.Body.Close()
			continue
		}
		return newHTTPError(resp)
	}
	return fmt.Errorf("onedrive: chunk upload exhausted retries")
}

func (m *onedriveMount) cancelUploadSession(uploadURL string) {
	req, err := http.NewRequest("DELETE", uploadURL, nil)
	if err != nil {
		return
	}
	resp, err := m.httpClient.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

// readAt implements api.RangeReader with a Graph Range request.
func (d *OneDriveDriver) readAt(ctx context.Context, path string, offset, length int64) ([]byte, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()
	p := fsutil.NormPath(path)
	metaResp, err := m.do(ctx, "GET", m.itemURL(p, ""), nil, nil)
	if err != nil {
		return nil, err
	}
	var item driveItem
	err = json.NewDecoder(bodylimit.MetadataReader(metaResp.Body)).Decode(&item)
	metaResp.Body.Close()
	if err != nil {
		return nil, err
	}
	if offset >= item.Size {
		return nil, io.EOF
	}
	if length == 0 {
		return []byte{}, nil
	}
	header := http.Header{"Range": {fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)}}
	resp, err := m.do(ctx, "GET", m.itemURL(p, "/content"), nil, header)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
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

// ReadAt implements api.RangeReader with a Graph Range request.
func (d *OneDriveDriver) ReadAt(ctx context.Context, path string, offset, length int64) ([]byte, error) {
	defer d.log.Load().Time("read_at")()
	return observe.Await(ctx, &d.observed, "read_at", path, func() ([]byte, error) { return d.readAt(oplog.WithOp(ctx, "read_at"), path, offset, length) })
}

// --- HTTP / auth ----------------------------------------------------------

var jsonHeader = http.Header{"Content-Type": {"application/json"}}

// do is the single entry point for authenticated Graph calls. It handles
// proactive token refresh, 401-driven refresh + retry, 429 Retry-After,
// and 5xx backoff. For requests with a body, the body must be seekable
// (bytes.Reader is — io.Reader is not, so we require a ReadSeeker-capable
// source at the call site).
func (m *onedriveMount) do(ctx context.Context, method, url string, body io.Reader, extra http.Header) (*http.Response, error) {
	url, err := m.guardBearerURL(url)
	if err != nil {
		return nil, err
	}
	var bodyReader *bytes.Reader
	if body != nil {
		// All internal callers pass *bytes.Reader; this is a tight, deliberate
		// contract so we can rewind on retry without extra allocations.
		br, ok := body.(*bytes.Reader)
		if !ok {
			return nil, fmt.Errorf("onedrive: internal error - body must be *bytes.Reader for retryable requests")
		}
		bodyReader = br
	}

	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := m.ensureToken(ctx); err != nil {
			return nil, err
		}
		if bodyReader != nil {
			bodyReader.Seek(0, io.SeekStart)
		}
		req, err := http.NewRequestWithContext(ctx, method, url, bodyReaderOrNil(bodyReader))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+m.token())
		for k, vs := range extra {
			for _, v := range vs {
				req.Header.Set(k, v)
			}
		}

		resp, err := m.httpClient.Do(req)
		if err != nil {
			if attempt < maxRetries {
				m.waitToRetry(ctx, attempt, nil, err)
				continue
			}
			return nil, err
		}
		if resp.StatusCode < 400 {
			return resp, nil
		}
		if resp.StatusCode == 401 && attempt == 0 {
			resp.Body.Close()
			if err := m.refresh(ctx); err != nil {
				return nil, err
			}
			m.log.Retry(oplog.Op(ctx), attempt+1, resp.StatusCode, nil, 0)
			continue
		}
		if shouldRetry(resp.StatusCode) && attempt < maxRetries {
			m.waitToRetry(ctx, attempt, resp, nil)
			resp.Body.Close()
			continue
		}
		err = newHTTPError(resp)
		return nil, err
	}
	return nil, fmt.Errorf("onedrive: exhausted retries for %s %s", method, url)
}

func bodyReaderOrNil(r *bytes.Reader) io.Reader {
	if r == nil {
		return nil
	}
	return r
}

func (m *onedriveMount) token() string {
	m.tokenMu.Lock()
	defer m.tokenMu.Unlock()
	return m.accessToken
}

// ensureToken refreshes proactively when within 60 s of expiry.
func (m *onedriveMount) ensureToken(ctx context.Context) error {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()
	m.tokenMu.Lock()
	stale := m.accessToken == "" || time.Until(m.expiresAt) < 60*time.Second
	m.tokenMu.Unlock()
	if !stale {
		return nil
	}
	return m.refreshLocked(ctx)
}

// refresh gets a new access token, and logs how that ended. Refreshes are
// serialized because the provider may rotate the refresh token on every use:
// two refreshes reading the same token can each be issued a new one, and the
// last write would lose the other.
func (m *onedriveMount) refresh(ctx context.Context) error {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()
	return m.refreshLocked(ctx)
}

func (m *onedriveMount) refreshLocked(ctx context.Context) error {
	status, err := m.requestToken(ctx)
	m.log.TokenRefresh(oplog.Op(ctx), status, err)
	return err
}

// requestToken gets a new access token. status is that of an answer that
// refused one.
func (m *onedriveMount) requestToken(ctx context.Context) (status int, err error) {
	refreshToken := m.refreshToken.get()
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {m.clientID},
	}
	if m.clientSecret != "" {
		form.Set("client_secret", m.clientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", m.tokenEndpoint(), strings.NewReader(form.Encode()))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b := bodylimit.Excerpt(resp.Body)
		// `invalid_grant` (HTTP 4xx) means Microsoft has rejected the
		// refresh token outright (revoked, expired through inactivity,
		// password changed, conditional-access policy, …). The
		// host-side supervisor watches for this prefix and kicks off
		// the OAuth re-authorise flow so the user never has to dig
		// into mount settings to fix it.
		//
		// Inspect the structured `error` field only — a substring
		// match would false-positive when "invalid_grant" appears
		// inside `error_description` of, say, an `invalid_client`
		// response.
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			var oerr struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(b, &oerr) == nil && oerr.Error == "invalid_grant" {
				return resp.StatusCode, fmt.Errorf("oauth_reauth_required: token refresh HTTP %d: %s", resp.StatusCode, string(b))
			}
		}
		return resp.StatusCode, fmt.Errorf("token refresh HTTP %d: %s", resp.StatusCode, string(b))
	}
	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := json.NewDecoder(bodylimit.MetadataReader(resp.Body)).Decode(&result); err != nil {
		return 0, err
	}
	if result.AccessToken == "" {
		return 0, fmt.Errorf("token refresh returned empty access_token")
	}

	m.tokenMu.Lock()
	m.accessToken = result.AccessToken
	if result.ExpiresIn > 0 {
		m.expiresAt = time.Now().Add(time.Duration(result.ExpiresIn) * time.Second)
	} else {
		m.expiresAt = time.Now().Add(55 * time.Minute)
	}
	// Microsoft may rotate the refresh token.
	if result.RefreshToken != "" {
		m.refreshToken.set(result.RefreshToken)
	}
	m.tokenMu.Unlock()
	return 0, nil
}

func shouldRetry(status int) bool {
	return status == 429 || status == 502 || status == 503 || status == 504
}

// waitToRetry logs that the attempt-th request failed, with resp or with err,
// and waits until it may be sent again.
func (m *onedriveMount) waitToRetry(ctx context.Context, attempt int, resp *http.Response, err error) {
	delay, status := backoffDuration(attempt), 0
	if resp != nil {
		status = resp.StatusCode
		if secs, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && secs > 0 && secs <= 120 {
			delay = time.Duration(secs) * time.Second
		}
	}
	m.log.Retry(oplog.Op(ctx), attempt+1, status, err, delay)
	time.Sleep(delay)
}

// backoffDuration is how long the attempt-th retry waits: 0.5 s, 1 s, 2 s,
// 4 s, then capped at 5 s. Separate from waitToRetry so it can be asserted on
// without spending the time.
func backoffDuration(attempt int) time.Duration {
	d := time.Duration(500*(1<<attempt)) * time.Millisecond
	if d > 5*time.Second {
		d = 5 * time.Second
	}
	return d
}

func newHTTPError(resp *http.Response) error {
	b := bodylimit.Excerpt(resp.Body)
	resp.Body.Close()
	return mapHTTPError(resp.StatusCode, b)
}

// mapHTTPError is the pure core of newHTTPError: given a status code
// and the response body bytes, it returns the corresponding api
// sentinel (404 / 403 / 409) or a formatted fallback. Broken out so
// tests don't have to synthesise *http.Response values and other
// drivers (gdrive, webdav) could adopt the same mapping without
// duplicating the switch.
func mapHTTPError(status int, body []byte) error {
	switch status {
	case 404:
		return api.ErrNotFound
	case 403:
		return api.ErrPermissionDenied
	case 409:
		return api.ErrExists
	}
	return fmt.Errorf("onedrive: HTTP %d: %s", status, strings.TrimSpace(string(body)))
}

// --- path helpers ---------------------------------------------------------

// graphPath returns the Graph "root:/..." infix for an internal path.
// Empty string for root, so callers can distinguish /me/drive/root from
// /me/drive/root:/something. Each segment is escaped individually so that
// slashes remain literal separators.
func graphPath(path string) string {
	trimmed := strings.Trim(fsutil.NormPath(path), "/")
	if trimmed == "" {
		return ""
	}
	parts := strings.Split(trimmed, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return ":/" + strings.Join(parts, "/")
}

// itemURL builds a Graph endpoint for a given internal path and suffix.
// suffix is "" for metadata, "/children", "/content", "/createUploadSession".
func (m *onedriveMount) itemURL(path, suffix string) string {
	gp := graphPath(path)
	if gp == "" {
		return m.base() + "/me/drive/root" + suffix
	}
	if suffix == "" {
		return m.base() + "/me/drive/root" + gp
	}
	return m.base() + "/me/drive/root" + gp + ":" + suffix
}

func joinPath(dir, name string) string {
	if dir == "/" {
		return "/" + name
	}
	return dir + "/" + name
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

// Context-aware api.Driver methods; each delegates the blocking call and
// returns as soon as the context is cancelled.

func (d *OneDriveDriver) Mount(ctx context.Context, config map[string]string) error {
	log := oplog.New(ctx, "onedrive")
	defer log.Time("mount")()
	return d.observed.Mount(ctx, func() error { return d.mount(config, log) })
}

func (d *OneDriveDriver) Unmount(ctx context.Context) error {
	defer d.log.Load().Time("unmount")()
	return d.observed.Unmount(ctx, func() error { return d.unmount() })
}

func (d *OneDriveDriver) Stat(ctx context.Context, path string) (api.FileInfo, error) {
	defer d.log.Load().Time("stat")()
	return observe.Await(ctx, &d.observed, "stat", path, func() (api.FileInfo, error) { return d.stat(path) })
}

func (d *OneDriveDriver) ListDir(ctx context.Context, path string) ([]api.FileInfo, error) {
	return observe.Await(ctx, &d.observed, "list_dir", path, func() ([]api.FileInfo, error) { return d.listdir(path) })
}

func (d *OneDriveDriver) OpenFile(ctx context.Context, path string) (io.ReadCloser, error) {
	defer d.log.Load().Time("open_file")()
	return observe.Open(ctx, &d.observed, path, func() (io.ReadCloser, error) { return d.openfile(path) })
}

func (d *OneDriveDriver) CreateFile(ctx context.Context, path string) (io.WriteCloser, error) {
	defer d.log.Load().Time("create_file")()
	return observe.Create(ctx, &d.observed, "create_file", path, func() (io.WriteCloser, error) { return d.createfile(path) })
}

func (d *OneDriveDriver) Mkdir(ctx context.Context, path string) error {
	defer d.log.Load().Time("mkdir")()
	return observe.AwaitErr(ctx, &d.observed, "mkdir", path, func() error { return d.mkdir(path) })
}

func (d *OneDriveDriver) Remove(ctx context.Context, path string) error {
	defer d.log.Load().Time("remove")()
	return observe.AwaitErr(ctx, &d.observed, "remove", path, func() error { return d.remove(path) })
}

func (d *OneDriveDriver) Rename(ctx context.Context, oldPath, newPath string) error {
	defer d.log.Load().Time("rename")()
	return observe.AwaitErr(ctx, &d.observed, "rename", oldPath, func() error { return d.rename(oldPath, newPath) })
}

func (d *OneDriveDriver) GetThumbnail(ctx context.Context, path string, sizePx int) ([]byte, error) {
	defer d.log.Load().Time("get_thumbnail")()
	return observe.Await(ctx, &d.observed, "get_thumbnail", path, func() ([]byte, error) { return d.getthumbnail(path, sizePx) })
}
