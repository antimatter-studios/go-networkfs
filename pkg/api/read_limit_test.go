package api

import (
	"context"
	"io"
	"strings"
	"testing"
)

const wantReadLimit = 64 << 20

type sizedReader struct {
	left   int64
	read   int64
	closed bool
}

func (r *sizedReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.left {
		p = p[:r.left]
	}
	for i := range p {
		p[i] = 'x'
	}
	r.left -= int64(len(p))
	r.read += int64(len(p))
	return len(p), nil
}

func (r *sizedReader) Close() error {
	r.closed = true
	return nil
}

type sizedOpenDriver struct {
	Driver
	reader io.ReadCloser
}

func (d sizedOpenDriver) OpenFile(context.Context, string) (io.ReadCloser, error) {
	return d.reader, nil
}

func TestReadFileContextAcceptsAFileAtTheReadLimit(t *testing.T) {
	r := &sizedReader{left: wantReadLimit}
	data, err := ReadFileContext(context.Background(), sizedOpenDriver{reader: r}, "/at-limit")
	if err != nil {
		t.Fatalf("ReadFileContext at limit: %v", err)
	}
	if int64(len(data)) != wantReadLimit {
		t.Errorf("read %d bytes, want %d", len(data), wantReadLimit)
	}
	if !r.closed {
		t.Error("download was not closed")
	}
}

func TestReadFileContextRejectsAFileOverTheReadLimit(t *testing.T) {
	r := &sizedReader{left: wantReadLimit + 1}
	data, err := ReadFileContext(context.Background(), sizedOpenDriver{reader: r}, "/over-limit")
	if err == nil {
		t.Fatalf("ReadFileContext read an oversized file of %d bytes without error", len(data))
	}
	if len(data) != 0 {
		t.Errorf("failed read returned %d bytes, want none", len(data))
	}
	if !strings.Contains(strings.ToLower(err.Error()), "limit") {
		t.Errorf("error %q does not mention the read limit", err)
	}
	if !r.closed {
		t.Error("download was not closed")
	}
}
