// dropbox/dropbox.go - Dropbox filesystem driver
//
// This package implements the api.Driver interface for Dropbox cloud
// storage via the Dropbox HTTP API.
//
// Migrated from an earlier Go backend (dropbox.go).

package dropbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/antimatter-studios/go-networkfs/internal/bodylimit"
	"github.com/antimatter-studios/go-networkfs/internal/mountslot"
	"github.com/antimatter-studios/go-networkfs/internal/observe"
	"github.com/antimatter-studios/go-networkfs/internal/oplog"
	"github.com/antimatter-studios/go-networkfs/internal/sentinel"
	"github.com/antimatter-studios/go-networkfs/internal/uploadbuffer"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/antimatter-studios/go-networkfs/pkg/fsutil"
	dbx "github.com/dropbox/dropbox-sdk-go-unofficial/v6/dropbox"
	"github.com/dropbox/dropbox-sdk-go-unofficial/v6/dropbox/files"
	"golang.org/x/oauth2"
)

// invalidGrantField matches the OAuth-structured `error: "invalid_grant"`
// field, allowing for any whitespace the JSON encoder might produce.
// Used instead of a raw substring check so an `error_description`
// that mentions "invalid_grant" doesn't false-positive into the
// reauth path.
var invalidGrantField = regexp.MustCompile(`"error"\s*:\s*"invalid_grant"`)

// Driver type ID - must match dispatcher registry
const DriverTypeID = 4

// Upload limits and defaults. Dropbox's single /files/upload request accepts
// files up to 150 MiB; above that the driver uses a sequential upload session.
// Each session request carries at most uploadChunkSize bytes except the last,
// which may be smaller.
const (
	defaultUploadThreshold = 150 << 20
	defaultUploadChunkSize = 8 << 20
)

func init() {
	// Register this driver with the global registry
	api.RegisterDriver(DriverTypeID, func() api.Driver {
		return &DropboxDriver{}
	})
}

// DropboxDriver implements the Driver interface for Dropbox connections
type DropboxDriver struct {
	// log is the current mount's (api.WithLogger).
	log atomic.Pointer[oplog.Log]
	// observed is the current mount's observer (api.WithObserver).
	observed observe.Slot
	mounts   mountslot.Slot[*dropboxMount]
}

// dropboxMount is one mount. A call reads the driver's current mount once and stays on
// it, and an upload stays on it until it is closed.
type dropboxMount struct {
	client          files.Client
	uploadThreshold int64
	uploadChunkSize int64
}

// uploadByteConfig reads an optional positive byte count from config,
// falling back to fallback when the key is absent.
func uploadByteConfig(config map[string]string, key string, fallback int64) (int64, error) {
	raw := strings.TrimSpace(config[key])
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return 0, &api.DriverError{
			Code:    10,
			Message: fmt.Sprintf("config %s must be a positive byte count, got %q", key, raw),
		}
	}
	return n, nil
}

// Name returns the driver identifier
func (d *DropboxDriver) Name() string {
	return "dropbox"
}

// Stats implements api.StatsProvider so the MountManager can hand
// our transport counters back through the C ABI.
func (d *DropboxDriver) Stats() *api.MountStats { return d.mounts.Stats() }

// Mount sets up the Dropbox API client.
//
// Config shapes (in priority order):
//
//  1. {app_key, refresh_token} — current PKCE flow. We wrap an
//     oauth2.Config with the app_key and Dropbox's token endpoint;
//     the SDK gets an *http.Client that auto-refreshes the access
//     token on expiry. No persisted access_token.
//
//  2. {access_token} — legacy long-lived token. Still accepted so
//     existing mounts keep working until the user re-authenticates;
//     remove once we've shipped the OAuth flow for a release.
//
// Mount fails if neither shape is present.
// applyAPIBase points the SDK at a substitute for the live API when
// api_base_url is set, which is what lets the driver be tested, or run against
// a mock, without Dropbox.
//
// It replaces the whole URL generator rather than setting Domain, because the
// SDK hardcodes https and varies the host by route. The host type is carried
// in the path so a substitute can still tell an API call from a content
// transfer.
func applyAPIBase(cfg *dbx.Config, base string) {
	base = strings.TrimRight(base, "/")
	if base == "" {
		return
	}
	cfg.URLGenerator = func(hostType, namespace, route string) string {
		return fmt.Sprintf("%s/%s/2/%s/%s", base, hostType, namespace, route)
	}
}

// CheckConfig implements api.ConfigChecker.
func (d *DropboxDriver) CheckConfig(config map[string]string) error {
	if config["app_key"] != "" && config["refresh_token"] != "" || config["access_token"] != "" {
		return nil
	}
	return &api.DriverError{
		Code:    10,
		Message: "config missing credentials: provide {app_key, refresh_token} (preferred) or legacy {access_token}",
	}
}

func (d *DropboxDriver) mount(config map[string]string, log *oplog.Log) error {
	if err := d.CheckConfig(config); err != nil {
		return err
	}
	threshold, err := uploadByteConfig(config, "upload_threshold", defaultUploadThreshold)
	if err != nil {
		return err
	}
	chunkSize, err := uploadByteConfig(config, "upload_chunk_size", defaultUploadChunkSize)
	if err != nil {
		return err
	}
	appKey := config["app_key"]
	refreshToken := config["refresh_token"]
	legacyToken := config["access_token"]

	pool, stats := mountslot.NewTransport(), &api.MountStats{}

	if appKey != "" && refreshToken != "" {
		// Modern PKCE flow. The oauth2.Token starts with no
		// AccessToken — the TokenSource immediately refreshes on
		// the first request because Expiry is zero (treated as
		// already-expired). Subsequent calls reuse the cached
		// access token until it ages out.
		oauthConf := &oauth2.Config{
			ClientID: appKey,
			Endpoint: oauth2.Endpoint{
				TokenURL: "https://api.dropbox.com/oauth2/token",
			},
		}
		tok := &oauth2.Token{
			RefreshToken: refreshToken,
			// AccessToken left empty + Expiry zero ⇒ first call
			// triggers a refresh.
		}
		// Wrap the OAuth-refreshing client so our CountingTransport
		// sees every request (including the silent token-refresh POSTs
		// the oauth2 transport issues).
		oauthCtx := context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{Transport: pool})
		// The outer source keeps the token, and asks the inner one only when
		// it needs another, so each call of the inner one is a refresh.
		tokens := oauth2.ReuseTokenSource(nil, refreshLog{source: oauthConf.TokenSource(oauthCtx, tok), log: log})
		httpClient := dropboxHTTPClient(oauth2.NewClient(oauthCtx, tokens), stats)
		cfg := dbx.Config{
			Client:   httpClient,
			LogLevel: dbx.LogInfo,
		}
		applyAPIBase(&cfg, config["api_base_url"])
		d.mounts.Replace(&dropboxMount{
			client:          files.New(cfg),
			uploadThreshold: threshold,
			uploadChunkSize: chunkSize,
		}, stats, nil, pool.Retire)
		d.log.Store(log)
		return nil
	}

	// Provide our own HTTP client so the SDK's transport flows
	// through the byte counter. The SDK still owns auth (it adds
	// the Bearer header from cfg.Token).
	cfg := dbx.Config{
		Token:    legacyToken,
		Client:   dropboxHTTPClient(&http.Client{Transport: pool}, stats),
		LogLevel: dbx.LogInfo,
	}
	applyAPIBase(&cfg, config["api_base_url"])
	d.mounts.Replace(&dropboxMount{
		client:          files.New(cfg),
		uploadThreshold: threshold,
		uploadChunkSize: chunkSize,
	}, stats, nil, pool.Retire)
	d.log.Store(log)
	return nil
}

// refreshLog logs each token its source gets. The oauth2 library gets them on
// its own, not knowing for which operation.
type refreshLog struct {
	source oauth2.TokenSource
	log    *oplog.Log
}

func (r refreshLog) Token() (*oauth2.Token, error) {
	token, err := r.source.Token()
	status := 0
	var refused *oauth2.RetrieveError
	if errors.As(err, &refused) && refused.Response != nil {
		status = refused.Response.StatusCode
	}
	r.log.TokenRefresh("token_refresh", status, err)
	return token, err
}

// Unmount closes the mount's idle connections, and the others as their
// requests finish.
func (d *DropboxDriver) unmount() error {
	return d.mounts.Clear()
}

// dbxPath normalizes a path for the Dropbox API.
// The root is represented as "" (empty string), not "/".
// All other paths must start with "/".
func dbxPath(path string) string {
	if path == "" || path == "/" {
		return ""
	}
	if !strings.HasPrefix(path, "/") {
		return "/" + path
	}
	return path
}

// wrapDbxError makes an error about a missing path match api.ErrNotFound,
// with the SDK's error still in reach. It adds a helpful hint when the Dropbox API reports a
// missing_scope error, and surfaces dead-refresh-token failures with
// the `oauth_reauth_required:` prefix so the host-side supervisor can
// auto-trigger an OAuth re-authorise flow without the user touching
// settings.
//
// Dropbox's PKCE refresh flow lives inside golang.org/x/oauth2 — token
// refreshes happen lazily on the first API call, so an invalid refresh
// token surfaces as an `oauth2.RetrieveError`-shaped string with body
// `{"error":"invalid_grant"…}` rather than a Mount-time failure.
//
// Reauth detection prefers the typed `*oauth2.RetrieveError` (parsing
// `Body` for the structured `error` field), and falls back to a
// regex over the formatted message that matches the same OAuth field
// shape — never a bare substring, which would false-positive on an
// `invalid_client` whose `error_description` happens to mention
// `invalid_grant`.
func wrapDbxError(err error) error {
	if err == nil {
		return nil
	}
	if isInvalidGrant(err) {
		return fmt.Errorf("oauth_reauth_required: %s", err.Error())
	}
	msg := err.Error()
	if strings.Contains(msg, "missing_scope") {
		return fmt.Errorf("Dropbox API error: missing required permission scope. Please check your app's permissions and access token. (error: %s)", msg)
	}
	if isNotFound(err) {
		return sentinel.Wrap(err, api.ErrNotFound)
	}
	return err
}

// isInvalidGrant reports whether err carries an OAuth `invalid_grant`
// signal in its structured `error` field (not just anywhere in the
// payload). Tries the typed *oauth2.RetrieveError first; falls back
// to a regex over the formatted message for SDK-wrapped errors that
// don't expose the typed value.
func isInvalidGrant(err error) bool {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) && invalidGrantField.Match(re.Body) {
		return true
	}
	return invalidGrantField.MatchString(err.Error())
}

// Stat retrieves file/directory info
func (d *DropboxDriver) stat(path string) (api.FileInfo, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.FileInfo{}, api.ErrNotConnected
	}
	defer release()

	p := dbxPath(path)

	// Dropbox: the root cannot be queried via GetMetadata; synthesize it.
	if p == "" {
		return api.FileInfo{
			Name:  "",
			Path:  "/",
			IsDir: true,
			Size:  0,
		}, nil
	}

	arg := files.NewGetMetadataArg(p)
	meta, err := m.client.GetMetadata(arg)
	if err != nil {
		return api.FileInfo{}, wrapDbxError(err)
	}

	switch m := meta.(type) {
	case *files.FileMetadata:
		return api.FileInfo{
			Name:    m.Name,
			Path:    path,
			IsDir:   false,
			Size:    int64(m.Size),
			ModTime: m.ServerModified.Unix(),
		}, nil
	case *files.FolderMetadata:
		return api.FileInfo{
			Name:  m.Name,
			Path:  path,
			IsDir: true,
			Size:  0,
		}, nil
	default:
		return api.FileInfo{
			Name:  fsutil.NameFromPath(path),
			Path:  path,
			IsDir: false,
		}, nil
	}
}

// ListDir returns directory entries
func (d *DropboxDriver) listdir(path string) ([]api.FileInfo, error) {
	return api.CollectDir(func(yield func(api.FileInfo) error) error {
		return d.listDirFunc(context.Background(), path, yield)
	})
}

// ListDirFunc implements api.DirStreamer, following list_folder's cursor
// until Dropbox reports no more.
func (d *DropboxDriver) ListDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
	return observe.List(&d.observed, path, yield, func(yield func(api.FileInfo) error) error {
		return d.listDirFunc(ctx, path, yield)
	})
}

func (d *DropboxDriver) listDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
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

	res, err := m.client.ListFolder(files.NewListFolderArg(dbxPath(path)))
	if err != nil {
		return wrapDbxError(err)
	}
	for {
		for _, entry := range res.Entries {
			var info api.FileInfo
			switch f := entry.(type) {
			case *files.FileMetadata:
				info = api.FileInfo{
					Name:    f.Name,
					Size:    int64(f.Size),
					ModTime: f.ServerModified.Unix(),
				}
			case *files.FolderMetadata:
				info = api.FileInfo{Name: f.Name, IsDir: true}
			default:
				continue
			}
			info.Path = strings.TrimRight(path, "/") + "/" + info.Name
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := yield(info); err != nil {
				return err
			}
		}
		if !res.HasMore {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		res, err = m.client.ListFolderContinue(files.NewListFolderContinueArg(res.Cursor))
		if err != nil {
			return wrapDbxError(err)
		}
	}
}

// OpenFile returns a reader for file contents
func (d *DropboxDriver) openfile(path string) (io.ReadCloser, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()

	arg := files.NewDownloadArg(dbxPath(path))
	_, content, err := m.client.Download(arg)
	if err != nil {
		return nil, wrapDbxError(err)
	}
	return content, nil
}

// dropboxWriter stages data until Close commits the upload.
type dropboxWriter struct {
	buf    uploadbuffer.Buffer
	mount  *dropboxMount
	path   string
	closed bool
}

func (w *dropboxWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, fmt.Errorf("writer closed")
	}
	return w.buf.Write(p)
}

// Abort implements api.Aborter: the staged upload is dropped before any of
// it is sent.
func (w *dropboxWriter) Abort() error {
	if w.closed {
		return nil
	}
	w.closed = true
	return w.buf.Discard()
}

func (w *dropboxWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	return w.buf.Finish(func(data *io.SectionReader) error {
		threshold := w.mount.uploadThreshold
		if threshold <= 0 {
			threshold = defaultUploadThreshold
		}
		if data.Size() > threshold {
			return w.mount.uploadSession(w.path, data)
		}
		arg := files.NewUploadArg(dbxPath(w.path))
		arg.Mode.Tag = "overwrite"
		_, err := w.mount.client.Upload(arg, &uploadBody{data})
		return wrapDbxError(err)
	})
}

// uploadSession sends a large file through a sequential Dropbox upload
// session: the first chunk starts the session, every middle chunk is appended
// at its offset, and the last chunk finishes the session with overwrite mode.
// A failed append or finish returns its error without finishing the session.
// Dropbox has no cancel endpoint for upload sessions, so an unfinished
// session is left uncommitted and expires on the provider side.
func (m *dropboxMount) uploadSession(path string, data *io.SectionReader) error {
	total := data.Size()
	chunkSize := m.uploadChunkSize
	if chunkSize <= 0 {
		chunkSize = defaultUploadChunkSize
	}

	first := total
	if first > chunkSize {
		first = chunkSize
	}
	start, err := m.client.UploadSessionStart(files.NewUploadSessionStartArg(),
		&uploadBody{io.NewSectionReader(data, 0, first)})
	if err != nil {
		return wrapDbxError(err)
	}
	if start == nil || start.SessionId == "" {
		return fmt.Errorf("Dropbox API error: upload session start returned no session id")
	}

	offset := first
	for total-offset > chunkSize {
		arg := files.NewUploadSessionAppendArg(files.NewUploadSessionCursor(start.SessionId, uint64(offset)))
		if err := m.client.UploadSessionAppendV2(arg,
			&uploadBody{io.NewSectionReader(data, offset, chunkSize)}); err != nil {
			return wrapDbxError(err)
		}
		offset += chunkSize
	}

	remaining := total - offset
	commit := files.NewCommitInfo(dbxPath(path))
	commit.Mode.Tag = "overwrite"
	arg := files.NewUploadSessionFinishArg(
		files.NewUploadSessionCursor(start.SessionId, uint64(offset)), commit)
	_, err = m.client.UploadSessionFinish(arg,
		&uploadBody{io.NewSectionReader(data, offset, remaining)})
	return wrapDbxError(err)
}

func (d *DropboxDriver) createfile(path string) (io.WriteCloser, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()

	// The upload stays with the mount it was begun on.
	return &dropboxWriter{
		mount: m,
		path:  path,
	}, nil
}

// Mkdir creates a directory
func (d *DropboxDriver) mkdir(path string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	arg := files.NewCreateFolderArg(dbxPath(path))
	_, err := m.client.CreateFolderV2(arg)
	return wrapDbxError(err)
}

// Remove deletes a file or directory (Dropbox's DeleteV2 handles both)
func (d *DropboxDriver) remove(path string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	arg := files.NewDeleteArg(dbxPath(path))
	_, err := m.client.DeleteV2(arg)
	return wrapDbxError(err)
}

// Rename moves/renames a file or directory
func (d *DropboxDriver) rename(oldPath, newPath string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	arg := files.NewRelocationArg(dbxPath(oldPath), dbxPath(newPath))
	_, err := m.client.MoveV2(arg)
	return wrapDbxError(err)
}

// checksum returns the file's native content_hash from get_metadata,
// without downloading the file. Dropbox's content hash is its own algorithm
// (4 MiB block SHA-256s, then SHA-256 of the block hashes), not a plain
// SHA-256 of the file.
func (d *DropboxDriver) checksum(path, algorithm string) (string, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return "", api.ErrNotConnected
	}
	defer release()

	algo := canonicalChecksumAlgorithm(algorithm)
	if algo != "" && algo != "DROPBOXCONTENTHASH" && algo != "CONTENTHASH" && algo != "DROPBOX" {
		return "", fmt.Errorf("%w: Dropbox offers its content hash only", api.ErrUnsupportedAlgorithm)
	}
	p := dbxPath(path)
	if p == "" {
		return "", &api.DriverError{Code: 5, Message: "dropbox: the root has no checksum"}
	}
	meta, err := m.client.GetMetadata(files.NewGetMetadataArg(p))
	if err != nil {
		return "", wrapDbxError(err)
	}
	file, ok := meta.(*files.FileMetadata)
	if !ok {
		return "", &api.DriverError{Code: 5, Message: "dropbox: not a file: " + path}
	}
	if file.ContentHash == "" {
		return "", &api.DriverError{Code: 5, Message: "dropbox: no content hash for " + path}
	}
	return strings.ToLower(file.ContentHash), nil
}

func canonicalChecksumAlgorithm(algo string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(algo) {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// thumbnailBucketTag returns the Dropbox ThumbnailSize tag value for
// the smallest provider bucket >= sizePx (long edge). Falls back to
// the largest bucket for unreasonably large requests.
func thumbnailBucketTag(sizePx int) string {
	switch {
	case sizePx <= 32:
		return files.ThumbnailSizeW32h32
	case sizePx <= 64:
		return files.ThumbnailSizeW64h64
	case sizePx <= 128:
		return files.ThumbnailSizeW128h128
	case sizePx <= 256:
		return files.ThumbnailSizeW256h256
	case sizePx <= 480:
		return files.ThumbnailSizeW480h320
	case sizePx <= 640:
		return files.ThumbnailSizeW640h480
	case sizePx <= 960:
		return files.ThumbnailSizeW960h640
	case sizePx <= 1024:
		return files.ThumbnailSizeW1024h768
	default:
		return files.ThumbnailSizeW2048h1536
	}
}

// GetThumbnail implements api.Thumbnailer for Dropbox using the
// files/get_thumbnail_v2 endpoint. Returns JPEG bytes.
func (d *DropboxDriver) getthumbnail(path string, sizePx int) ([]byte, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()

	resource := &files.PathOrLink{
		Tagged: dbx.Tagged{Tag: files.PathOrLinkPath},
		Path:   dbxPath(path),
	}
	arg := files.NewThumbnailV2Arg(resource)
	arg.Format = &files.ThumbnailFormat{Tagged: dbx.Tagged{Tag: files.ThumbnailFormatJpeg}}
	arg.Size = &files.ThumbnailSize{Tagged: dbx.Tagged{Tag: thumbnailBucketTag(sizePx)}}

	_, content, err := m.client.GetThumbnailV2(arg)
	if err != nil {
		return nil, wrapDbxError(err)
	}
	defer content.Close()

	data, err := bodylimit.Read(content, bodylimit.Thumbnail)
	if err != nil {
		return nil, wrapDbxError(err)
	}
	return data, nil
}

// readAt implements api.RangeReader with a Dropbox Range download.
func (d *DropboxDriver) readAt(path string, offset, length int64) ([]byte, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()
	meta, err := m.client.GetMetadata(files.NewGetMetadataArg(dbxPath(path)))
	if err != nil {
		return nil, wrapDbxError(err)
	}
	if fm, ok := meta.(*files.FileMetadata); ok && offset >= int64(fm.Size) {
		return nil, io.EOF
	}
	if length == 0 {
		return []byte{}, nil
	}
	arg := files.NewDownloadArg(dbxPath(path))
	arg.ExtraHeaders = map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)}
	_, content, err := m.client.Download(arg)
	if err != nil {
		return nil, wrapDbxError(err)
	}
	defer content.Close()
	data, err := io.ReadAll(io.LimitReader(content, length))
	if err != nil && len(data) == 0 {
		return nil, wrapDbxError(err)
	}
	if len(data) == 0 {
		return nil, io.EOF
	}
	return data, nil
}

// ReadAt implements api.RangeReader with a Dropbox Range download.
func (d *DropboxDriver) ReadAt(ctx context.Context, path string, offset, length int64) ([]byte, error) {
	defer d.log.Load().Time("read_at")()
	return observe.Await(ctx, &d.observed, "read_at", path, func() ([]byte, error) { return d.readAt(path, offset, length) })
}

// Context-aware api.Driver methods; each delegates the blocking call and
// returns as soon as the context is cancelled.

func (d *DropboxDriver) Mount(ctx context.Context, config map[string]string) error {
	log := oplog.New(ctx, "dropbox")
	defer log.Time("mount")()
	return d.observed.Mount(ctx, func() error { return d.mount(config, log) })
}

func (d *DropboxDriver) Unmount(ctx context.Context) error {
	defer d.log.Load().Time("unmount")()
	return d.observed.Unmount(ctx, func() error { return d.unmount() })
}

func (d *DropboxDriver) Stat(ctx context.Context, path string) (api.FileInfo, error) {
	defer d.log.Load().Time("stat")()
	return observe.Await(ctx, &d.observed, "stat", path, func() (api.FileInfo, error) { return d.stat(path) })
}

func (d *DropboxDriver) ListDir(ctx context.Context, path string) ([]api.FileInfo, error) {
	return observe.Await(ctx, &d.observed, "list_dir", path, func() ([]api.FileInfo, error) { return d.listdir(path) })
}

func (d *DropboxDriver) OpenFile(ctx context.Context, path string) (io.ReadCloser, error) {
	defer d.log.Load().Time("open_file")()
	return observe.Open(ctx, &d.observed, path, func() (io.ReadCloser, error) { return d.openfile(path) })
}

func (d *DropboxDriver) CreateFile(ctx context.Context, path string) (io.WriteCloser, error) {
	defer d.log.Load().Time("create_file")()
	return observe.Create(ctx, &d.observed, "create_file", path, func() (io.WriteCloser, error) { return d.createfile(path) })
}

func (d *DropboxDriver) Mkdir(ctx context.Context, path string) error {
	defer d.log.Load().Time("mkdir")()
	return observe.AwaitErr(ctx, &d.observed, "mkdir", path, func() error { return d.mkdir(path) })
}

func (d *DropboxDriver) Remove(ctx context.Context, path string) error {
	defer d.log.Load().Time("remove")()
	return observe.AwaitErr(ctx, &d.observed, "remove", path, func() error { return d.remove(path) })
}

func (d *DropboxDriver) Rename(ctx context.Context, oldPath, newPath string) error {
	defer d.log.Load().Time("rename")()
	return observe.AwaitErr(ctx, &d.observed, "rename", oldPath, func() error { return d.rename(oldPath, newPath) })
}

func (d *DropboxDriver) GetThumbnail(ctx context.Context, path string, sizePx int) ([]byte, error) {
	defer d.log.Load().Time("get_thumbnail")()
	return observe.Await(ctx, &d.observed, "get_thumbnail", path, func() ([]byte, error) { return d.getthumbnail(path, sizePx) })
}

// Checksum implements api.Checksumer from Dropbox's content_hash metadata.
func (d *DropboxDriver) Checksum(ctx context.Context, path, algorithm string) (string, error) {
	defer d.log.Load().Time("checksum")()
	return observe.Await(ctx, &d.observed, "checksum", path, func() (string, error) { return d.checksum(path, algorithm) })
}
