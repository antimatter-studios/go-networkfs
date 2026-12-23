package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/minio/minio-go/v7"
)

// answer is what the stand-in for S3 says to one request: an error code with
// its status, or, with no code, success with body.
type answer struct {
	status int
	code   string
	body   string
}

const emptyListing = `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`

// request names the S3 call r makes.
func request(r *http.Request) string {
	switch {
	case r.URL.Query().Has("list-type"):
		return "List"
	case r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "":
		return "Copy"
	case r.Method == http.MethodHead && strings.Trim(r.URL.Path, "/") == "bucket":
		return "HeadBucket"
	}
	return map[string]string{
		http.MethodHead: "Head", http.MethodGet: "Get", http.MethodPut: "Put", http.MethodDelete: "Delete",
	}[r.Method]
}

// mountAnswering mounts a bucket whose server answers each request with what
// answers holds for its name, or for "*", and otherwise succeeds. The mount's
// own bucket check always succeeds.
func mountAnswering(t *testing.T, answers map[string]answer) *S3Driver {
	t.Helper()
	var mounted atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if !mounted.Load() {
			return
		}
		name := request(r)
		a, ok := answers[name]
		if !ok {
			a = answers["*"]
		}
		if a.code != "" {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(a.status)
			fmt.Fprintf(w, `<Error><Code>%s</Code><Message>refused by the test</Message></Error>`, a.code)
			return
		}
		body := a.body
		if body == "" {
			switch name {
			case "List":
				body = emptyListing
			case "Copy":
				body = `<CopyObjectResult><ETag>"etag"</ETag><LastModified>2026-01-02T03:04:05Z</LastModified></CopyObjectResult>`
			case "Get":
				body = "content"
			}
		}
		w.Header().Set("ETag", `"etag"`)
		w.Header().Set("Last-Modified", "Thu, 03 Dec 2026 00:00:00 GMT")
		switch name {
		case "Head":
			w.Header().Set("Content-Length", "7")
		case "HeadBucket":
		case "Delete":
			w.WriteHeader(http.StatusNoContent)
		default:
			_, _ = io.WriteString(w, body)
		}
	}))
	t.Cleanup(server.Close)
	d := &S3Driver{}
	if err := d.Mount(context.Background(), remountServer.Config(server.URL)); err != nil {
		t.Fatalf("mount: %v", err)
	}
	t.Cleanup(func() { _ = d.Unmount(context.Background()) })
	mounted.Store(true)
	return d
}

// operations is every call that can reach the server for a path.
var operations = map[string]func(*S3Driver) error{
	"Stat": func(d *S3Driver) error {
		_, err := d.Stat(context.Background(), "/a.txt")
		return err
	},
	"ListDir": func(d *S3Driver) error {
		_, err := d.ListDir(context.Background(), "/dir")
		return err
	},
	"OpenFile": func(d *S3Driver) error {
		r, err := d.OpenFile(context.Background(), "/a.txt")
		if err == nil {
			_ = r.Close()
		}
		return err
	},
	"ReadAt": func(d *S3Driver) error {
		_, err := d.ReadAt(context.Background(), "/a.txt", 0, 4)
		return err
	},
	"Checksum": func(d *S3Driver) error {
		_, err := d.Checksum(context.Background(), "/a.txt", "")
		return err
	},
	"CreateFile": func(d *S3Driver) error {
		w, err := d.CreateFile(context.Background(), "/a.txt")
		if err != nil {
			return err
		}
		if _, err := io.WriteString(w, "content"); err != nil {
			return err
		}
		return w.Close()
	},
	"Mkdir":  func(d *S3Driver) error { return d.Mkdir(context.Background(), "/dir") },
	"Remove": func(d *S3Driver) error { return d.Remove(context.Background(), "/a.txt") },
	"Rename": func(d *S3Driver) error { return d.Rename(context.Background(), "/a.txt", "/b.txt") },
}

// requireCode fails unless S3's own error is still reachable, with code.
func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	var response minio.ErrorResponse
	if !errors.As(err, &response) {
		t.Fatalf("error %v (%T) does not hold a minio.ErrorResponse", err, err)
	}
	if response.Code != code {
		t.Errorf("S3 code = %q, want %q", response.Code, code)
	}
}

func TestRefusedRequestIsPermissionDenied(t *testing.T) {
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			err := operation(mountAnswering(t, map[string]answer{"*": {status: 403, code: "AccessDenied"}}))
			if !errors.Is(err, api.ErrPermissionDenied) {
				t.Errorf("error %v (%T) does not match api.ErrPermissionDenied", err, err)
			}
			if errors.Is(err, api.ErrNotFound) {
				t.Errorf("error %v matches api.ErrNotFound", err)
			}
			requireCode(t, err, "AccessDenied")
		})
	}
}

// A refused credential is a 403 with a code of its own.
func TestRefusedCredentialIsPermissionDenied(t *testing.T) {
	for _, code := range []string{"InvalidAccessKeyId", "SignatureDoesNotMatch"} {
		t.Run(code, func(t *testing.T) {
			err := operations["ListDir"](mountAnswering(t, map[string]answer{"*": {status: 403, code: code}}))
			if !errors.Is(err, api.ErrPermissionDenied) {
				t.Errorf("error %v (%T) does not match api.ErrPermissionDenied", err, err)
			}
			requireCode(t, err, code)
		})
	}
}

// A policy can allow some requests and refuse others, so an operation of
// several requests reports a refusal of any of them.
func TestRefusalOfALaterRequestIsPermissionDenied(t *testing.T) {
	denied := answer{status: 403, code: "AccessDenied"}
	missing := answer{status: 404, code: "NoSuchKey"}
	child := answer{body: `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>a.txt/child</Key><Size>3</Size><LastModified>2026-01-02T03:04:05Z</LastModified></Contents></ListBucketResult>`}
	for _, c := range []struct {
		name, operation string
		answers         map[string]answer
	}{
		{"read of a file", "ReadAt", map[string]answer{"Get": denied}},
		{"delete of a file", "Remove", map[string]answer{"Delete": denied}},
		{"delete of a directory", "Remove", map[string]answer{"Head": missing, "Delete": denied}},
		{"copy of a file", "Rename", map[string]answer{"Copy": denied}},
		{"delete after a copy", "Rename", map[string]answer{"Delete": denied}},
		{"copy of a directory", "Rename", map[string]answer{"Head": missing, "List": child, "Copy": denied}},
		{"delete after a directory copy", "Rename", map[string]answer{"Head": missing, "List": child, "Delete": denied}},
		// Listing is allowed and shows no directory: the refused HEAD is the
		// only answer there is about the file.
		{"head before stat", "Stat", map[string]answer{"Head": denied}},
		{"head before remove", "Remove", map[string]answer{"Head": denied}},
		{"head before rename", "Rename", map[string]answer{"Head": denied}},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := operations[c.operation](mountAnswering(t, c.answers))
			if !errors.Is(err, api.ErrPermissionDenied) {
				t.Fatalf("%s error %v (%T) does not match api.ErrPermissionDenied", c.operation, err, err)
			}
			requireCode(t, err, "AccessDenied")
		})
	}
}

// A directory is found by its listing, whatever HEAD said of the bare key.
func TestStatFindsADirectoryWhenHeadIsRefused(t *testing.T) {
	info, err := mountAnswering(t, map[string]answer{
		"Head": {status: 403, code: "AccessDenied"},
		"List": {body: `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>dir/child</Key><Size>3</Size><LastModified>2026-01-02T03:04:05Z</LastModified></Contents></ListBucketResult>`},
	}).Stat(context.Background(), "/dir")
	if err != nil || !info.IsDir {
		t.Errorf("Stat = %+v, %v, want a directory", info, err)
	}
}

func TestMissingFileIsNotFound(t *testing.T) {
	for _, name := range []string{"Stat", "OpenFile", "ReadAt", "Checksum", "Rename"} {
		t.Run(name, func(t *testing.T) {
			missing := answer{status: 404, code: "NoSuchKey"}
			err := operations[name](mountAnswering(t, map[string]answer{"Head": missing, "Get": missing}))
			if !errors.Is(err, api.ErrNotFound) {
				t.Fatalf("error %v (%T) does not match api.ErrNotFound", err, err)
			}
			// Stat and Rename answer from an empty listing, which is no error
			// of S3's.
			if name != "Stat" && name != "Rename" {
				requireCode(t, err, "NoSuchKey")
			}
		})
	}
}

// A bucket that is gone says nothing about one file: a caller told "file not
// found" could take every file for deleted.
//
// The answer to a HEAD has no body, so there the code for a missing bucket is
// lost and only asking about the bucket tells the two apart.
func TestMissingBucketIsNotAMissingFile(t *testing.T) {
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			err := operation(mountAnswering(t, map[string]answer{"*": {status: 404, code: "NoSuchBucket"}}))
			if errors.Is(err, api.ErrNotFound) {
				t.Errorf("error %v matches api.ErrNotFound", err)
			}
			requireCode(t, err, "NoSuchBucket")
		})
	}
}

// OpenFile asks for the object's metadata only, so a refusal of its content
// arrives with the first Read.
func TestRefusedContentIsReportedByRead(t *testing.T) {
	for _, c := range []struct {
		code   string
		denied bool
	}{
		{"AccessDenied", true},
		// S3 answers 403 for an archived object too, which no permission opens.
		{"InvalidObjectState", false},
	} {
		t.Run(c.code, func(t *testing.T) {
			d := mountAnswering(t, map[string]answer{"Get": {status: 403, code: c.code}})
			r, err := d.OpenFile(context.Background(), "/a.txt")
			if err != nil {
				t.Fatalf("OpenFile: %v", err)
			}
			defer r.Close()
			_, err = io.ReadAll(r)
			if got := errors.Is(err, api.ErrPermissionDenied); got != c.denied {
				t.Errorf("error %v (%T) matches api.ErrPermissionDenied: %v, want %v", err, err, got, c.denied)
			}
			requireCode(t, err, c.code)
		})
	}
}

func TestErrorKeepsTheServersMessage(t *testing.T) {
	err := operations["ListDir"](mountAnswering(t, map[string]answer{"*": {status: 403, code: "AccessDenied"}}))
	if err == nil || !strings.Contains(err.Error(), "refused by the test") {
		t.Errorf("error %v lost the server's message", err)
	}
}
