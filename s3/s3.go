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
	"fmt"
	"io"
	"strings"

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
	connected bool
	client    *minio.Client
	bucket    string
	// prefix is either "" or "something/". Paths from callers are
	// joined onto it: "/a/b" -> prefix + "a/b".
	prefix string
	// Per-mount transport counters fed by api.CountingTransport. The
	// host-side IOStatsCollector polls a Snapshot() each tick.
	stats *api.MountStats
}

// Name returns the driver identifier.
func (d *S3Driver) Name() string {
	return "s3"
}

// Stats implements api.StatsProvider so the MountManager can hand
// our transport counters back through the C ABI.
func (d *S3Driver) Stats() *api.MountStats { return d.stats }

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
func (d *S3Driver) Mount(mountID int, config map[string]string) error {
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

	d.stats = &api.MountStats{}

	// Base the byte counter on minio's own tuned DefaultTransport
	// (DisableCompression, S3-friendly idle/keepalive timeouts, optional
	// SSL_CERT_FILE handling) rather than http.DefaultTransport — passing
	// our wrapper via Options.Transport replaces the SDK's transport
	// entirely, so we have to re-supply the same base it would have built.
	baseTransport, err := minio.DefaultTransport(secure)
	if err != nil {
		return &api.DriverError{Code: 12, Message: "s3 default transport: " + err.Error()}
	}

	opts := &minio.Options{
		Creds:     credentials.NewStaticV4(accessKey, secretKey, config["session_token"]),
		Secure:    secure,
		Region:    region,
		Transport: api.NewCountingTransport(baseTransport, d.stats),
	}
	if strings.EqualFold(config["use_path_style"], "true") {
		opts.BucketLookup = minio.BucketLookupPath
	}

	client, err := minio.New(endpoint, opts)
	if err != nil {
		return &api.DriverError{Code: 12, Message: "s3 new client: " + err.Error()}
	}

	ok, err := client.BucketExists(context.Background(), bucket)
	if err != nil {
		return &api.DriverError{Code: 12, Message: "s3 bucket check: " + err.Error()}
	}
	if !ok {
		return &api.DriverError{Code: 12, Message: "s3: bucket not found: " + bucket}
	}

	d.client = client
	d.bucket = bucket
	d.prefix = normalizePrefix(config["prefix"])
	d.connected = true
	return nil
}

// Unmount drops the client. minio-go pools HTTP connections internally;
// letting the *Client go out of scope is enough.
func (d *S3Driver) Unmount(mountID int) error {
	d.client = nil
	d.connected = false
	return nil
}

// Stat retrieves file/directory metadata.
func (d *S3Driver) Stat(mountID int, path string) (api.FileInfo, error) {
	if !d.connected || d.client == nil {
		return api.FileInfo{}, api.ErrNotConnected
	}

	p := fsutil.NormPath(path)
	if p == "/" {
		return api.FileInfo{Name: "", Path: "/", IsDir: true}, nil
	}

	key := d.toKey(p)

	// File?
	if info, err := d.client.StatObject(context.Background(), d.bucket, key, minio.StatObjectOptions{}); err == nil {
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := d.client.ListObjects(ctx, d.bucket, minio.ListObjectsOptions{
		Prefix:    dirPrefix,
		Recursive: false,
		MaxKeys:   1,
	})
	if obj, ok := <-ch; ok {
		if obj.Err != nil {
			return api.FileInfo{}, obj.Err
		}
		return api.FileInfo{
			Name:  fsutil.NameFromPath(p),
			Path:  p,
			IsDir: true,
		}, nil
	}

	return api.FileInfo{}, api.ErrNotFound
}

// ListDir returns a directory whole: ListDirFunc collected.
func (d *S3Driver) ListDir(mountID int, path string) ([]api.FileInfo, error) {
	return api.CollectDir(func(yield func(api.FileInfo) error) error {
		return d.ListDirFunc(context.Background(), mountID, path, yield)
	})
}

// listPageSize is how many keys one listing request asks for.
const listPageSize = 1000

// ListDirFunc implements api.DirStreamer. Objects and common prefixes are
// yielded together in the order of their keys. A file and a directory of one
// name are reported once, as the file.
func (d *S3Driver) ListDirFunc(ctx context.Context, mountID int, path string, yield func(api.FileInfo) error) error {
	if !d.connected || d.client == nil {
		return api.ErrNotConnected
	}

	p := fsutil.NormPath(path)
	dirPrefix := d.toKey(p)
	if dirPrefix != "" && !strings.HasSuffix(dirPrefix, "/") {
		dirPrefix += "/"
	}
	trimmed := strings.TrimRight(p, "/")

	core := minio.Core{Client: d.client}
	names := listedNames{}
	for token := ""; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := core.ListObjectsV2(d.bucket, dirPrefix, "", token, "/", listPageSize)
		if err != nil {
			return err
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
func (d *S3Driver) OpenFile(mountID int, path string) (io.ReadCloser, error) {
	if !d.connected || d.client == nil {
		return nil, api.ErrNotConnected
	}
	key := d.toKey(fsutil.NormPath(path))

	obj, err := d.client.GetObject(context.Background(), d.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	// GetObject is lazy: StatObject surfaces not-found / permission errors
	// before returning the stream so callers see them on OpenFile rather
	// than on the first Read.
	if _, err := obj.Stat(); err != nil {
		obj.Close()
		return nil, err
	}
	return obj, nil
}

// s3Writer stages the upload to determine its length before PutObject.
type s3Writer struct {
	buf    uploadbuffer.Buffer
	driver *S3Driver
	path   string
	closed bool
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
	return w.buf.Discard()
}

func (w *s3Writer) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	return w.buf.Finish(func(data *io.SectionReader) error {
		if w.driver == nil || w.driver.client == nil {
			return api.ErrNotConnected
		}
		key := w.driver.toKey(w.path)
		_, err := w.driver.client.PutObject(context.Background(), w.driver.bucket, key,
			data, data.Size(), minio.PutObjectOptions{ContentType: "application/octet-stream"})
		return err
	})
}

func (d *S3Driver) CreateFile(mountID int, path string) (io.WriteCloser, error) {
	if !d.connected || d.client == nil {
		return nil, api.ErrNotConnected
	}
	return &s3Writer{driver: d, path: fsutil.NormPath(path)}, nil
}

// Mkdir creates a zero-byte `path/` placeholder object. This is the
// same convention the S3 console uses so that empty directories persist.
func (d *S3Driver) Mkdir(mountID int, path string) error {
	if !d.connected || d.client == nil {
		return api.ErrNotConnected
	}
	key := d.toKey(fsutil.NormPath(path))
	if !strings.HasSuffix(key, "/") {
		key += "/"
	}
	_, err := d.client.PutObject(context.Background(), d.bucket, key,
		bytes.NewReader(nil), 0,
		minio.PutObjectOptions{ContentType: "application/x-directory"})
	return err
}

// Remove deletes a file or an (empty) directory. Directories are
// recognised via the `path/` placeholder. Non-empty directories return
// an error — matching POSIX rmdir semantics; callers that want rm -r
// should list and delete recursively.
func (d *S3Driver) Remove(mountID int, path string) error {
	if !d.connected || d.client == nil {
		return api.ErrNotConnected
	}

	p := fsutil.NormPath(path)
	key := d.toKey(p)

	// File path.
	if _, err := d.client.StatObject(context.Background(), d.bucket, key, minio.StatObjectOptions{}); err == nil {
		return d.client.RemoveObject(context.Background(), d.bucket, key, minio.RemoveObjectOptions{})
	}

	// Directory: must be empty (ignoring its own placeholder).
	dirPrefix := key + "/"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hasChildren := false
	for obj := range d.client.ListObjects(ctx, d.bucket, minio.ListObjectsOptions{
		Prefix:    dirPrefix,
		Recursive: true,
		MaxKeys:   2,
	}) {
		if obj.Err != nil {
			return obj.Err
		}
		if obj.Key == dirPrefix {
			continue
		}
		hasChildren = true
		break
	}
	if hasChildren {
		return &api.DriverError{Code: 30, Message: "s3: directory not empty: " + p}
	}

	return d.client.RemoveObject(context.Background(), d.bucket, dirPrefix, minio.RemoveObjectOptions{})
}

// Rename moves/renames a file or directory. S3 has no native rename:
// for files we copy + delete; for directories we recursively copy every
// object under the source prefix to the destination prefix, then delete.
func (d *S3Driver) Rename(mountID int, oldPath, newPath string) error {
	if !d.connected || d.client == nil {
		return api.ErrNotConnected
	}

	srcKey := d.toKey(fsutil.NormPath(oldPath))
	dstKey := d.toKey(fsutil.NormPath(newPath))

	// File?
	if _, err := d.client.StatObject(context.Background(), d.bucket, srcKey, minio.StatObjectOptions{}); err == nil {
		if _, err := d.client.CopyObject(context.Background(),
			minio.CopyDestOptions{Bucket: d.bucket, Object: dstKey},
			minio.CopySrcOptions{Bucket: d.bucket, Object: srcKey}); err != nil {
			return err
		}
		return d.client.RemoveObject(context.Background(), d.bucket, srcKey, minio.RemoveObjectOptions{})
	}

	// Directory: walk every descendant.
	srcPrefix := srcKey + "/"
	dstPrefix := dstKey + "/"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var toDelete []string
	for obj := range d.client.ListObjects(ctx, d.bucket, minio.ListObjectsOptions{
		Prefix:    srcPrefix,
		Recursive: true,
	}) {
		if obj.Err != nil {
			return obj.Err
		}
		newKey := dstPrefix + strings.TrimPrefix(obj.Key, srcPrefix)
		if _, err := d.client.CopyObject(context.Background(),
			minio.CopyDestOptions{Bucket: d.bucket, Object: newKey},
			minio.CopySrcOptions{Bucket: d.bucket, Object: obj.Key}); err != nil {
			return err
		}
		toDelete = append(toDelete, obj.Key)
	}

	if len(toDelete) == 0 {
		return api.ErrNotFound
	}

	for _, k := range toDelete {
		if err := d.client.RemoveObject(context.Background(), d.bucket, k, minio.RemoveObjectOptions{}); err != nil {
			return err
		}
	}
	return nil
}

// --- internal helpers ------------------------------------------------------

// toKey maps a driver-facing path ("/foo/bar.txt") to an S3 object key,
// honouring the configured prefix.
//
// IT TRIMS ONE SEPARATOR, NOT ALL OF THEM, and s3_test.go's TestToKey pins
// that deliberately. So on its own toKey("//") is the key "/" — an empty
// first segment, which is a different object from the one every other code
// path computes. It is not reachable through the driver: every call site is
// d.toKey(fsutil.NormPath(path)), and NormPath's output carries exactly one
// leading separator. FuzzToKeyStaysUnderPrefix fuzzes that COMPOSITION rather than
// this function alone, because the composition is what the driver has and
// asserting containment on the bare function would be asserting a contract it
// does not offer.
func (d *S3Driver) toKey(path string) string {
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
