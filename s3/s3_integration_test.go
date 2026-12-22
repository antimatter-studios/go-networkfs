//go:build s3_integration

// Integration tests for the S3 driver. They need a real S3 service, because
// the driver's behaviour is the behaviour of the protocol: key layout, the
// zero-byte object that stands in for a directory, and the copy-then-delete
// that stands in for a rename. None of that is exercised by testing the path
// helpers alone.
//
// MinIO speaks the protocol and runs in a container, so `make test-s3` gives
// the same server locally and in CI.
//
//	make test-s3
//
// Or by hand, against anything S3-compatible:
//
//	S3_ENDPOINT=127.0.0.1:9000 S3_BUCKET=testbucket \
//	  S3_ACCESS_KEY=minioadmin S3_SECRET_KEY=minioadmin S3_SECURE=false \
//	  go test -tags=s3_integration -v ./s3/...
//
// Without the tag the file is skipped entirely, so a plain `go test ./...`
// never needs a server.

package s3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func env(key string) string { return os.Getenv(key) }

func requireEnv(t *testing.T) map[string]string {
	t.Helper()
	cfg := map[string]string{
		"endpoint":          env("S3_ENDPOINT"),
		"bucket":            env("S3_BUCKET"),
		"access_key_id":     env("S3_ACCESS_KEY"),
		"secret_access_key": env("S3_SECRET_KEY"),
		"secure":            env("S3_SECURE"),
		"use_path_style":    "true",
		"prefix":            env("S3_PREFIX"),
	}
	// The variable names are listed, not derived from the config keys: the
	// derivation named S3_SECRET_ACCESS_KEY, which is not what anything reads.
	var missing []string
	for _, v := range []string{"S3_ENDPOINT", "S3_BUCKET", "S3_ACCESS_KEY", "S3_SECRET_KEY"} {
		if env(v) == "" {
			missing = append(missing, v)
		}
	}
	if len(missing) > 0 {
		// A FAILURE, NOT A SKIP. The build tag is the switch for "there is a
		// server": asking for it is asking for one, so an unset address here
		// is either a rig that did not export what it should have or a
		// hand-run `go test -tags=s3_integration` — and a skip reports both
		// as a pass. Issue #33.
		t.Fatalf("S3 integration cannot run: %s unset. Run `chore test:s3` "+
			"(or `chore test`), which starts the server and exports them.",
			strings.Join(missing, ", "))
	}
	return cfg
}

// ensureBucket creates the test bucket if the service does not have it. Mount
// requires the bucket to exist, so this cannot be left to the driver.
func ensureBucket(t *testing.T, cfg map[string]string) {
	t.Helper()
	client, err := minio.New(cfg["endpoint"], &minio.Options{
		Creds:        credentials.NewStaticV4(cfg["access_key_id"], cfg["secret_access_key"], ""),
		Secure:       strings.EqualFold(cfg["secure"], "true"),
		Region:       "us-east-1",
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		t.Fatalf("minio client: %v", err)
	}
	ctx := context.Background()
	exists, err := client.BucketExists(ctx, cfg["bucket"])
	if err != nil {
		t.Fatalf("bucket check: %v", err)
	}
	if !exists {
		if err := client.MakeBucket(ctx, cfg["bucket"], minio.MakeBucketOptions{}); err != nil {
			t.Fatalf("make bucket: %v", err)
		}
	}
}

func mountIntegration(t *testing.T) *S3Driver {
	t.Helper()
	cfg := requireEnv(t)
	ensureBucket(t, cfg)
	d := &S3Driver{}
	if err := d.Mount(context.Background(), cfg); err != nil {
		t.Fatalf("mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
	return d
}

// uniqueDir keeps concurrent runs from colliding in a shared bucket.
func uniqueDir(t *testing.T) string {
	return "/gonfs-" + strings.ReplaceAll(t.Name(), "/", "-") + "-" + time.Now().Format("150405.000")
}

func writeFile(t *testing.T, d *S3Driver, path string, body []byte) {
	t.Helper()
	w, err := d.CreateFile(context.Background(), path)
	if err != nil {
		t.Fatalf("CreateFile %s: %v", path, err)
	}
	if _, err := w.Write(body); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}
}

func TestIntegrationMountRejectsMissingBucket(t *testing.T) {
	cfg := requireEnv(t)
	cfg["bucket"] = "definitely-not-a-bucket-" + time.Now().Format("150405.000")

	d := &S3Driver{}
	err := d.Mount(context.Background(), cfg)
	if err == nil {
		_ = d.Unmount(context.Background())
		t.Fatal("expected a mount against a missing bucket to fail")
	}
	if !strings.Contains(err.Error(), "bucket") {
		t.Errorf("error does not mention the bucket: %v", err)
	}
}

func TestIntegrationCreateReadRemove(t *testing.T) {
	d := mountIntegration(t)
	dir := uniqueDir(t)
	path := dir + "/hello.txt"
	body := []byte("hello world")

	writeFile(t, d, path, body)

	fi, err := d.Stat(context.Background(), path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if fi.IsDir {
		t.Error("file reported as a directory")
	}
	if fi.Size != int64(len(body)) {
		t.Errorf("size %d, want %d", fi.Size, len(body))
	}

	r, err := d.OpenFile(context.Background(), path)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	got, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Errorf("read %q, want %q", got, body)
	}

	if err := d.Remove(context.Background(), path); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := d.Stat(context.Background(), path); err == nil {
		t.Error("Stat succeeded after Remove")
	}
}

func TestIntegrationListDir(t *testing.T) {
	d := mountIntegration(t)
	dir := uniqueDir(t)

	for _, name := range []string{"a.txt", "b.txt"} {
		writeFile(t, d, dir+"/"+name, []byte(name))
	}
	if err := d.Mkdir(context.Background(), dir+"/sub"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	t.Cleanup(func() { _ = d.Remove(context.Background(), dir) })

	entries, err := d.ListDir(context.Background(), dir)
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}

	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.Name] = e.IsDir
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		if _, ok := seen[name]; !ok {
			t.Errorf("%s missing from listing %v", name, seen)
		}
	}
	if isDir, ok := seen["sub"]; !ok {
		t.Errorf("sub missing from listing %v", seen)
	} else if !isDir {
		t.Error("sub not reported as a directory")
	}
}

// A directory in S3 is a zero-byte object with a trailing slash. Stat has to
// report it as one, since there is nothing else to go on.
func TestIntegrationMkdirStat(t *testing.T) {
	d := mountIntegration(t)
	dir := uniqueDir(t)

	if err := d.Mkdir(context.Background(), dir); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	t.Cleanup(func() { _ = d.Remove(context.Background(), dir) })

	fi, err := d.Stat(context.Background(), dir)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if !fi.IsDir {
		t.Error("directory not reported as one")
	}
}

// Rename is a copy followed by a delete, so both halves need checking.
func TestIntegrationRename(t *testing.T) {
	d := mountIntegration(t)
	dir := uniqueDir(t)
	src, dst := dir+"/before.txt", dir+"/after.txt"
	body := []byte("move me")

	writeFile(t, d, src, body)
	t.Cleanup(func() { _ = d.Remove(context.Background(), dst) })

	if err := d.Rename(context.Background(), src, dst); err != nil {
		t.Fatalf("Rename: %v", err)
	}

	if _, err := d.Stat(context.Background(), src); err == nil {
		t.Error("source still present after rename")
	}

	r, err := d.OpenFile(context.Background(), dst)
	if err != nil {
		t.Fatalf("OpenFile after rename: %v", err)
	}
	got, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatalf("read after rename: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Errorf("content changed across rename: %q, want %q", got, body)
	}
}

func TestIntegrationStatMissing(t *testing.T) {
	d := mountIntegration(t)
	if _, err := d.Stat(context.Background(), uniqueDir(t)+"/nope.txt"); err == nil {
		t.Error("Stat of a missing key succeeded")
	}
}

// The checksum is the server's ETag, read with HEAD, never a download of
// the object. "hello world" has a published MD5, so the fixture's answer is
// checked against a constant rather than against a hash this code computed.
func TestIntegrationChecksumMatchesKnownMD5(t *testing.T) {
	d := mountIntegration(t)
	path := uniqueDir(t) + "/checksum.txt"
	body := []byte("hello world")
	writeFile(t, d, path, body)
	t.Cleanup(func() { _ = d.Remove(context.Background(), path) })

	const want = "5eb63bbbe01eeed093cb22bb8f5acdc3"
	got, err := api.Checksum(context.Background(), d, path, "MD5")
	if err != nil {
		t.Fatalf("Checksum: %v", err)
	}
	if got != want {
		t.Errorf("Checksum = %q, want %q", got, want)
	}
	// The algorithm name is case-insensitive.
	got, err = d.Checksum(context.Background(), path, "md5")
	if err != nil || got != want {
		t.Errorf("Checksum(md5) = %q, %v, want %q", got, err, want)
	}
}

func TestIntegrationChecksumRejectsUnsupportedAlgorithm(t *testing.T) {
	d := mountIntegration(t)
	path := uniqueDir(t) + "/checksum-algo.txt"
	writeFile(t, d, path, []byte("hello world"))
	t.Cleanup(func() { _ = d.Remove(context.Background(), path) })

	if _, err := d.Checksum(context.Background(), path, "SHA-256"); !errors.Is(err, api.ErrUnsupportedAlgorithm) {
		t.Errorf("Checksum(SHA-256) = %v, want ErrUnsupportedAlgorithm", err)
	}
}

func TestIntegrationReadAt(t *testing.T) {
	d := mountIntegration(t)
	dir := uniqueDir(t)
	path := dir + "/range.txt"
	const body = "0123456789abcdef"
	writeFile(t, d, path, []byte(body))
	t.Cleanup(func() { _ = d.Remove(context.Background(), dir) })

	got, err := api.ReadAt(context.Background(), d, path, 4, 6)
	if err != nil {
		t.Fatalf("ReadAt middle: %v", err)
	}
	if string(got) != body[4:10] {
		t.Errorf("middle range = %q, want %q", got, body[4:10])
	}
	if _, err := api.ReadAt(context.Background(), d, path, int64(len(body)), 6); !errors.Is(err, io.EOF) {
		t.Errorf("ReadAt at end = %v, want io.EOF", err)
	}
	if _, err := api.ReadAt(context.Background(), d, path, int64(len(body))+5, 6); !errors.Is(err, io.EOF) {
		t.Errorf("ReadAt past end = %v, want io.EOF", err)
	}
	got, err = api.ReadAt(context.Background(), d, path, 12, 99)
	if err != nil {
		t.Fatalf("ReadAt short tail: %v", err)
	}
	if string(got) != body[12:] {
		t.Errorf("short tail = %q, want %q", got, body[12:])
	}
}
