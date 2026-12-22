// s3/s3.go - S3-compatible object storage filesystem driver
//
// This package implements the api.Driver interface for S3 and
// S3-compatible backends (AWS S3, MinIO, Cloudflare R2, Backblaze B2
// S3-compatible, Wasabi, ...) via the minio-go v7 client.
//
// S3 is a flat key/value store; "directories" are synthesised via the
// delimiter="/" convention. Mkdir writes an empty `path/` placeholder
// (the same convention the AWS console uses) so that otherwise-empty
// directories still show up in ListDir.

package s3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/antimatter-studios/go-networkfs/internal/mountslot"
	"github.com/antimatter-studios/go-networkfs/internal/observe"
	"github.com/antimatter-studios/go-networkfs/internal/oplog"
	"github.com/antimatter-studios/go-networkfs/internal/uploadbuffer"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/antimatter-studios/go-networkfs/pkg/fsutil"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// Driver type ID - must match dispatcher registry
const DriverTypeID = 7

func init() {
	api.RegisterDriver(DriverTypeID, func() api.Driver {
		return &S3Driver{}
	})
}

// S3Driver implements the Driver interface for S3-compatible storage.
type S3Driver struct {
	// log is the current mount's (api.WithLogger).
	log atomic.Pointer[oplog.Log]
	// observed is the current mount's observer (api.WithObserver).
	observed observe.Slot
	mounts   mountslot.Slot[*s3Mount]
}

type s3Mount struct {
	client *minio.Client
	bucket string
	// prefix is either "" or "something/". Paths from callers are
	// joined onto it: "/a/b" -> prefix + "a/b".
	prefix string
}

// Name returns the driver identifier.
func (d *S3Driver) Name() string {
	return "s3"
}

// Stats implements api.StatsProvider so the MountManager can hand
// our transport counters back through the C ABI.
func (d *S3Driver) Stats() *api.MountStats { return d.mounts.Stats() }

// CheckConfig implements api.ConfigChecker.
func (d *S3Driver) CheckConfig(config map[string]string) error {
	if config["endpoint"] == "" || config["bucket"] == "" || config["access_key_id"] == "" || config["secret_access_key"] == "" {
		return &api.DriverError{Code: 10, Message: "s3: endpoint, bucket, access_key_id, and secret_access_key are required"}
	}
	// Building a client checks the endpoint, and reaches no server.
	if _, err := minio.New(config["endpoint"], &minio.Options{Secure: !strings.EqualFold(config["secure"], "false")}); err != nil {
		return &api.DriverError{Code: 12, Message: "s3 new client: " + err.Error()}
	}
	return nil
}

// Mount establishes an S3 client.
//
// Config keys (strings):
//
//	endpoint          - host[:port] of the S3 service (required).
//	                    e.g. "s3.amazonaws.com", "minio.local:9000",
//	                    "<account>.r2.cloudflarestorage.com".
//	bucket            - bucket name (required)
//	access_key_id     - access key (required)
//	secret_access_key - secret key (required)
//	session_token     - optional temporary STS token
//	region            - AWS region; default "us-east-1"
//	secure            - "true"/"false"; default "true" (HTTPS)
//	prefix            - optional key prefix treated as the filesystem root
//	use_path_style    - "true" forces path-style addressing (MinIO etc.)
func (d *S3Driver) mount(config map[string]string, log *oplog.Log) error {
	if err := d.CheckConfig(config); err != nil {
		return err
	}
	endpoint := config["endpoint"]
	bucket := config["bucket"]
	accessKey := config["access_key_id"]
	secretKey := config["secret_access_key"]

	secure := true
	if v := config["secure"]; strings.EqualFold(v, "false") {
		secure = false
	}

	region := config["region"]
	if region == "" {
		region = "us-east-1"
	}

	stats := &api.MountStats{}

	// Base the byte counter on minio's own tuned DefaultTransport
	// (DisableCompression, S3-friendly idle/keepalive timeouts, optional
	// SSL_CERT_FILE handling) rather than http.DefaultTransport — passing
	// our wrapper via Options.Transport replaces the SDK's transport
	// entirely, so we have to re-supply the same base it would have built.
	baseTransport, err := minio.DefaultTransport(secure)
	if err != nil {
		return &api.DriverError{Code: 12, Message: "s3 default transport: " + err.Error()}
	}

	// Until a successful mount takes ownership, clean up the candidate pool.
	published := false
	defer func() {
		if !published {
			baseTransport.CloseIdleConnections()
		}
	}()

	opts := &minio.Options{
		Creds:     credentials.NewStaticV4(accessKey, secretKey, config["session_token"]),
		Secure:    secure,
		Region:    region,
		Transport: api.NewCountingTransport(log.RetryTransport(baseTransport), stats),
	}
	if strings.EqualFold(config["use_path_style"], "true") {
		opts.BucketLookup = minio.BucketLookupPath
	}

	client, err := minio.New(endpoint, opts)
	if err != nil {
		return &api.DriverError{Code: 12, Message: "s3 new client: " + err.Error()}
	}

	ok, err := client.BucketExists(oplog.Background("mount"), bucket)
	if err != nil {
		return &api.DriverError{Code: 12, Message: "s3 bucket check: " + err.Error()}
	}
	if !ok {
		return &api.DriverError{Code: 12, Message: "s3: bucket not found: " + bucket}
	}

	m := &s3Mount{client: client, bucket: bucket, prefix: normalizePrefix(config["prefix"])}
	d.mounts.Replace(m, stats, nil, baseTransport.CloseIdleConnections)
	d.log.Store(log)
	published = true
	return nil
}

// Unmount retires the client and closes its idle HTTP connections.
func (d *S3Driver) unmount() error {
	return d.mounts.Clear()
}

// Stat retrieves file/directory metadata.
func (d *S3Driver) stat(path string) (api.FileInfo, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.FileInfo{}, api.ErrNotConnected
	}
	defer release()

	p := fsutil.NormPath(path)
	if p == "/" {
		return api.FileInfo{Name: "", Path: "/", IsDir: true}, nil
	}

	key := m.toKey(p)

	// File?
	info, headErr := m.client.StatObject(oplog.Background("stat"), m.bucket, key, minio.StatObjectOptions{})
	if headErr == nil {
		return api.FileInfo{
			Name:    fsutil.NameFromPath(p),
			Path:    p,
			Size:    info.Size,
			IsDir:   false,
			ModTime: info.LastModified.Unix(),
		}, nil
	}

	// Directory? A key exists under `key/` (either a placeholder or a
	// child). MaxKeys=1 means the channel yields at most one event, so
	// a single receive is enough — a for-range loop that always exits
	// on the first iteration was tripping staticcheck SA4004.
	dirPrefix := key + "/"
	ctx, cancel := context.WithCancel(oplog.Background("stat"))
	ch := m.client.ListObjects(ctx, m.bucket, minio.ListObjectsOptions{
		Prefix:    dirPrefix,
		Recursive: false,
		MaxKeys:   1,
	})
	defer stopListing(cancel, ch)
	if obj, ok := <-ch; ok {
		if obj.Err != nil {
			return api.FileInfo{}, mapError(obj.Err)
		}
		return api.FileInfo{
			Name:  fsutil.NameFromPath(p),
			Path:  p,
			IsDir: true,
		}, nil
	}

	// No directory either. Unless S3 said the file is missing, what it did say
	// is the answer.
	if !isMissingKey(headErr) {
		return api.FileInfo{}, mapError(headErr)
	}
	return api.FileInfo{}, api.ErrNotFound
}

// ListDir returns a directory whole: ListDirFunc collected.
func (d *S3Driver) listdir(path string) ([]api.FileInfo, error) {
	return api.CollectDir(func(yield func(api.FileInfo) error) error {
		return d.listDirFunc(context.Background(), path, yield)
	})
}

// listPageSize is how many keys one listing request asks for.
const listPageSize = 1000

// ListDirFunc implements api.DirStreamer. Objects and common prefixes are
// yielded together in the order of their keys. A file and a directory of one
// name are reported once, as the file.
func (d *S3Driver) ListDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
	return observe.List(&d.observed, path, yield, func(yield func(api.FileInfo) error) error {
		return d.listDirFunc(ctx, path, yield)
	})
}

func (d *S3Driver) listDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
	done, yield := d.log.Load().TimeListing(yield)
	defer done()
	ctx = oplog.WithOp(ctx, "list_dir")
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	p := fsutil.NormPath(path)
	dirPrefix := m.toKey(p)
	if dirPrefix != "" && !strings.HasSuffix(dirPrefix, "/") {
		dirPrefix += "/"
	}
	trimmed := strings.TrimRight(p, "/")

	core := minio.Core{Client: m.client}
	names := listedNames{}
	for token := ""; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := core.ListObjectsV2(m.bucket, dirPrefix, "", token, "/", listPageSize)
		if err != nil {
			return mapError(err)
		}

		objects, prefixes := page.Contents, page.CommonPrefixes
		for len(objects) > 0 || len(prefixes) > 0 {
			var entry api.FileInfo
			var key string
			if len(prefixes) == 0 || (len(objects) > 0 && objects[0].Key < prefixes[0].Prefix) {
				obj := objects[0]
				objects, key = objects[1:], obj.Key
				entry = api.FileInfo{Size: obj.Size, ModTime: obj.LastModified.Unix()}
			} else {
				key = prefixes[0].Prefix
				prefixes = prefixes[1:]
			}

			rel := strings.TrimPrefix(key, dirPrefix)
			if strings.HasSuffix(rel, "/") {
				entry = api.FileInfo{IsDir: true}
			}
			entry.Name = strings.TrimSuffix(rel, "/")
			// An empty name is the directory's own placeholder.
			if entry.Name == "" || !names.first(rel) {
				continue
			}
			entry.Path = trimmed + "/" + entry.Name
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := yield(entry); err != nil {
				return err
			}
		}

		if !page.IsTruncated {
			return nil
		}
		if page.NextContinuationToken == "" || page.NextContinuationToken == token {
			return fmt.Errorf("s3: listing %s is truncated with no way to continue", p)
		}
		token = page.NextContinuationToken
	}
}

// listedNames tells whether a directory's entry was listed before, for keys
// arriving in order, as S3 lists them. It keeps only what could still be
// repeated: the last key, and the files whose directory of the same name,
// "name/", has yet to sort past. Those are all prefixes of one another, so
// there are never more of them than a key is long.
type listedNames struct {
	last  string
	files []string
}

// first reports whether rel, a name under the directory with a trailing slash
// when it is a directory, is the first entry of its name.
func (n *listedNames) first(rel string) bool {
	if rel == n.last {
		return false
	}
	n.last = rel
	kept := n.files[:0]
	repeated := false
	for _, file := range n.files {
		switch asDir := file + "/"; {
		case asDir == rel:
			repeated = true
		case asDir > rel:
			kept = append(kept, file)
		}
	}
	n.files = kept
	if repeated {
		return false
	}
	if !strings.HasSuffix(rel, "/") {
		n.files = append(n.files, rel)
	}
	return true
}

// OpenFile returns a streaming reader for the object.
func (d *S3Driver) openfile(path string) (io.ReadCloser, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	key := m.toKey(fsutil.NormPath(path))

	ctx, cancel := context.WithCancel(oplog.Background("open_file"))
	obj, err := m.client.GetObject(ctx, m.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		cancel()
		release()
		return nil, mapError(err)
	}
	// GetObject is lazy: StatObject surfaces not-found / permission errors
	// before returning the stream so callers see them on OpenFile rather
	// than on the first Read.
	if _, err := obj.Stat(); err != nil {
		cancel()
		obj.Close()
		err = m.mapHeadError(oplog.Background("open_file"), err)
		release()
		return nil, err
	}
	return &leasedObject{Object: obj, release: release, cancel: cancel}, nil
}

// readAt implements api.RangeReader with a Range request to the object.
func (d *S3Driver) readAt(ctx context.Context, path string, offset, length int64) ([]byte, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	defer release()
	key := m.toKey(fsutil.NormPath(path))
	info, err := m.client.StatObject(ctx, m.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return nil, m.mapHeadError(ctx, err)
	}
	if offset >= info.Size {
		return nil, io.EOF
	}
	if length == 0 {
		return []byte{}, nil
	}
	end := offset + length - 1
	if end < offset {
		end = offset + length
	}
	opts := minio.GetObjectOptions{}
	opts.SetRange(offset, end)
	obj, err := m.client.GetObject(ctx, m.bucket, key, opts)
	if err != nil {
		return nil, mapError(err)
	}
	defer obj.Close()
	data, err := io.ReadAll(io.LimitReader(obj, length))
	if err != nil && len(data) == 0 && errors.Is(err, io.EOF) {
		return nil, io.EOF
	}
	if err != nil && len(data) == 0 {
		return nil, mapError(err)
	}
	if len(data) == 0 {
		return nil, io.EOF
	}
	return data, nil
}

// ReadAt implements api.RangeReader with a Range request to the object.
func (d *S3Driver) ReadAt(ctx context.Context, path string, offset, length int64) ([]byte, error) {
	defer d.log.Load().Time("read_at")()
	return observe.Await(ctx, &d.observed, "read_at", path, func() ([]byte, error) { return d.readAt(oplog.WithOp(ctx, "read_at"), path, offset, length) })
}

// leasedObject keeps the old HTTP pool associated with a lazy download
// until the caller closes it.
type leasedObject struct {
	*minio.Object
	release func()
	cancel  context.CancelFunc
	once    sync.Once
}

// Read reports a refusal of the content, which OpenFile does not ask for.
func (o *leasedObject) Read(p []byte) (int, error) {
	n, err := o.Object.Read(p)
	return n, mapError(err)
}

func (o *leasedObject) Close() error {
	defer o.once.Do(o.release)
	// Cancel the request first: Object.Close waits for the object's mutex,
	// which a Read blocked on the network holds until its request ends.
	o.cancel()
	return o.Object.Close()
}

// s3Writer stages the upload to determine its length before PutObject.
type s3Writer struct {
	buf     uploadbuffer.Buffer
	mount   *s3Mount
	release func()
	key     string
	closed  bool
}

func (w *s3Writer) Write(p []byte) (int, error) {
	if w.closed {
		return 0, fmt.Errorf("writer closed")
	}
	return w.buf.Write(p)
}

// Abort implements api.Aborter: the staged upload is dropped before any of
// it is sent.
func (w *s3Writer) Abort() error {
	if w.closed {
		return nil
	}
	w.closed = true
	if w.release != nil {
		defer w.release()
	}
	return w.buf.Discard()
}

func (w *s3Writer) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	if w.release != nil {
		defer w.release()
	}
	return w.buf.Finish(func(data *io.SectionReader) error {
		if w.mount == nil {
			return api.ErrNotConnected
		}
		_, err := w.mount.client.PutObject(oplog.Background("create_file"), w.mount.bucket, w.key,
			data, data.Size(), minio.PutObjectOptions{ContentType: "application/octet-stream"})
		return mapError(err)
	})
}

func (d *S3Driver) createfile(path string) (io.WriteCloser, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return nil, api.ErrNotConnected
	}
	return &s3Writer{mount: m, release: release, key: m.toKey(fsutil.NormPath(path))}, nil
}

// Mkdir creates a zero-byte `path/` placeholder object. This is the
// same convention the S3 console uses so that empty directories persist.
func (d *S3Driver) mkdir(path string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()
	key := m.toKey(fsutil.NormPath(path))
	if !strings.HasSuffix(key, "/") {
		key += "/"
	}
	_, err := m.client.PutObject(oplog.Background("mkdir"), m.bucket, key,
		bytes.NewReader(nil), 0,
		minio.PutObjectOptions{ContentType: "application/x-directory"})
	return mapError(err)
}

// Remove deletes a file or a directory and, for a directory, everything
// below it recursively. Directories are recognised via the `path/`
// placeholder or by keys under `path/`. A path with neither a file nor a
// directory returns api.ErrNotFound.
func (d *S3Driver) remove(path string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	p := fsutil.NormPath(path)
	key := m.toKey(p)

	// File path.
	_, headErr := m.client.StatObject(oplog.Background("remove"), m.bucket, key, minio.StatObjectOptions{})
	if headErr == nil {
		return mapError(m.client.RemoveObject(oplog.Background("remove"), m.bucket, key, minio.RemoveObjectOptions{}))
	}

	// Directory: collect every key under its prefix, including its placeholder.
	dirPrefix := key + "/"
	ctx, cancel := context.WithCancel(oplog.Background("remove"))

	var keys []string
	objects := m.client.ListObjects(ctx, m.bucket, minio.ListObjectsOptions{
		Prefix:    dirPrefix,
		Recursive: true,
	})
	defer stopListing(cancel, objects)
	for obj := range objects {
		if obj.Err != nil {
			return mapError(obj.Err)
		}
		keys = append(keys, obj.Key)
	}
	for _, k := range keys {
		if err := m.client.RemoveObject(oplog.Background("remove"), m.bucket, k, minio.RemoveObjectOptions{}); err != nil {
			return mapError(err)
		}
	}
	if len(keys) > 0 {
		return nil
	}

	// Nothing shows a directory, and S3 did not say the file is missing: it may
	// still be there, so it must not be reported as removed.
	if !isMissingKey(headErr) {
		return mapError(headErr)
	}

	// S3 answers the DELETE of a missing key with success, so the empty
	// listing is what tells there was nothing to remove.
	if err := m.client.RemoveObject(oplog.Background("remove"), m.bucket, dirPrefix, minio.RemoveObjectOptions{}); err != nil {
		return mapError(err)
	}
	return api.ErrNotFound
}

// Rename moves/renames a file or directory. S3 has no native rename:
// for files we copy + delete; for directories we recursively copy every
// object under the source prefix to the destination prefix, then delete.
func (d *S3Driver) rename(oldPath, newPath string) error {
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()

	srcKey := m.toKey(fsutil.NormPath(oldPath))
	dstKey := m.toKey(fsutil.NormPath(newPath))

	// File?
	_, headErr := m.client.StatObject(oplog.Background("rename"), m.bucket, srcKey, minio.StatObjectOptions{})
	if headErr == nil {
		if _, err := m.client.CopyObject(oplog.Background("rename"),
			minio.CopyDestOptions{Bucket: m.bucket, Object: dstKey},
			minio.CopySrcOptions{Bucket: m.bucket, Object: srcKey}); err != nil {
			return mapError(err)
		}
		return mapError(m.client.RemoveObject(oplog.Background("rename"), m.bucket, srcKey, minio.RemoveObjectOptions{}))
	}

	// Directory: walk every descendant.
	srcPrefix := srcKey + "/"
	dstPrefix := dstKey + "/"

	ctx, cancel := context.WithCancel(oplog.Background("rename"))

	var toDelete []string
	objects := m.client.ListObjects(ctx, m.bucket, minio.ListObjectsOptions{
		Prefix:    srcPrefix,
		Recursive: true,
	})
	defer stopListing(cancel, objects)
	for obj := range objects {
		if obj.Err != nil {
			return mapError(obj.Err)
		}
		newKey := dstPrefix + strings.TrimPrefix(obj.Key, srcPrefix)
		if _, err := m.client.CopyObject(oplog.Background("rename"),
			minio.CopyDestOptions{Bucket: m.bucket, Object: newKey},
			minio.CopySrcOptions{Bucket: m.bucket, Object: obj.Key}); err != nil {
			return mapError(err)
		}
		toDelete = append(toDelete, obj.Key)
	}

	if len(toDelete) == 0 {
		if !isMissingKey(headErr) {
			return mapError(headErr)
		}
		return api.ErrNotFound
	}

	for _, k := range toDelete {
		if err := m.client.RemoveObject(oplog.Background("rename"), m.bucket, k, minio.RemoveObjectOptions{}); err != nil {
			return mapError(err)
		}
	}
	return nil
}

// checksum returns the object's native ETag from HEAD, without downloading
// the object. For a single-part object the ETag is the MD5 of the bytes.
// Multipart objects carry a "hash-parts" ETag, which is not an MD5.
func (d *S3Driver) checksum(path, algorithm string) (string, error) {
	m, release := d.mounts.Acquire()
	if m == nil {
		return "", api.ErrNotConnected
	}
	defer release()

	p := fsutil.NormPath(path)
	if p == "/" {
		return "", &api.DriverError{Code: 5, Message: "s3: the root has no checksum"}
	}
	algo := canonicalChecksumAlgorithm(algorithm)
	if algo != "" && algo != "MD5" && algo != "ETAG" {
		return "", fmt.Errorf("%w: s3 offers MD5 (the ETag) only", api.ErrUnsupportedAlgorithm)
	}

	info, err := m.client.StatObject(oplog.Background("checksum"), m.bucket, m.toKey(p), minio.StatObjectOptions{})
	if err != nil {
		return "", m.mapHeadError(oplog.Background("checksum"), err)
	}
	etag := strings.ToLower(strings.Trim(strings.TrimSpace(info.ETag), "\""))
	if etag == "" {
		return "", &api.DriverError{Code: 5, Message: "s3: the server reported no ETag for " + path}
	}
	if algo == "MD5" && strings.Contains(etag, "-") {
		return "", fmt.Errorf("%w: %s is a multipart ETag, not a whole-file MD5",
			api.ErrUnsupportedAlgorithm, etag)
	}
	return etag, nil
}

func canonicalChecksumAlgorithm(algo string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(algo) {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	switch b.String() {
	case "", "ETAG":
		return "ETAG"
	case "MD5":
		return "MD5"
	}
	return b.String()
}

// --- internal helpers ------------------------------------------------------

// stopListing waits for MinIO's listing goroutine before releasing the mount.
func stopListing(cancel context.CancelFunc, objects <-chan minio.ObjectInfo) {
	cancel()
	for range objects {
	}
}

// toKey maps a driver-facing path ("/foo/bar.txt") to an S3 object key,
// honouring the configured prefix.
//
// IT TRIMS ONE SEPARATOR, NOT ALL OF THEM, and s3_test.go's TestToKey pins
// that deliberately. So on its own toKey("//") is the key "/" — an empty
// first segment, which is a different object from the one every other code
// path computes. It is not reachable through the driver: every call site is
// m.toKey(fsutil.NormPath(path)), and NormPath's output carries exactly one
// leading separator. FuzzToKeyStaysUnderPrefix fuzzes that COMPOSITION rather than
// this function alone, because the composition is what the driver has and
// asserting containment on the bare function would be asserting a contract it
// does not offer.
func (d *s3Mount) toKey(path string) string {
	p := strings.TrimPrefix(path, "/")
	if d.prefix == "" {
		return p
	}
	return d.prefix + p
}

// normalizePrefix turns user input into either "" or "segment/...".
func normalizePrefix(prefix string) string {
	prefix = strings.Trim(prefix, "/")
	if prefix == "" {
		return ""
	}
	return prefix + "/"
}

//

// Context-aware api.Driver methods; each delegates the blocking call and
// returns as soon as the context is cancelled.

func (d *S3Driver) Mount(ctx context.Context, config map[string]string) error {
	log := oplog.New(ctx, "s3")
	defer log.Time("mount")()
	return d.observed.Mount(ctx, func() error { return d.mount(config, log) })
}

func (d *S3Driver) Unmount(ctx context.Context) error {
	defer d.log.Load().Time("unmount")()
	return d.observed.Unmount(ctx, func() error { return d.unmount() })
}

func (d *S3Driver) Stat(ctx context.Context, path string) (api.FileInfo, error) {
	defer d.log.Load().Time("stat")()
	return observe.Await(ctx, &d.observed, "stat", path, func() (api.FileInfo, error) { return d.stat(path) })
}

func (d *S3Driver) ListDir(ctx context.Context, path string) ([]api.FileInfo, error) {
	return observe.Await(ctx, &d.observed, "list_dir", path, func() ([]api.FileInfo, error) { return d.listdir(path) })
}

func (d *S3Driver) OpenFile(ctx context.Context, path string) (io.ReadCloser, error) {
	defer d.log.Load().Time("open_file")()
	return observe.Open(ctx, &d.observed, path, func() (io.ReadCloser, error) { return d.openfile(path) })
}

func (d *S3Driver) CreateFile(ctx context.Context, path string) (io.WriteCloser, error) {
	defer d.log.Load().Time("create_file")()
	return observe.Create(ctx, &d.observed, "create_file", path, func() (io.WriteCloser, error) { return d.createfile(path) })
}

func (d *S3Driver) Mkdir(ctx context.Context, path string) error {
	defer d.log.Load().Time("mkdir")()
	return observe.AwaitErr(ctx, &d.observed, "mkdir", path, func() error { return d.mkdir(path) })
}

func (d *S3Driver) Remove(ctx context.Context, path string) error {
	defer d.log.Load().Time("remove")()
	return observe.AwaitErr(ctx, &d.observed, "remove", path, func() error { return d.remove(path) })
}

func (d *S3Driver) Rename(ctx context.Context, oldPath, newPath string) error {
	defer d.log.Load().Time("rename")()
	return observe.AwaitErr(ctx, &d.observed, "rename", oldPath, func() error { return d.rename(oldPath, newPath) })
}

// Checksum implements api.Checksumer from the object's ETag, read with HEAD.
func (d *S3Driver) Checksum(ctx context.Context, path, algorithm string) (string, error) {
	defer d.log.Load().Time("checksum")()
	return observe.Await(ctx, &d.observed, "checksum", path, func() (string, error) { return d.checksum(path, algorithm) })
}
