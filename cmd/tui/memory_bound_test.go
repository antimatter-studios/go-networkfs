package main

import (
	"io"
	"strings"
	"testing"
)

type countedImageReader struct {
	remaining int
	read      int
}

func (r *countedImageReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.remaining)
	clear(p[:n])
	r.read += n
	r.remaining -= n
	return n, nil
}

func TestImagePreviewReadBound(t *testing.T) {
	reader := &countedImageReader{remaining: 2 * previewSizeLimit}
	p := loadImage(preview{}, reader, imgITerm, false)
	if p.kind != previewError || p.err == nil || !strings.Contains(p.err.Error(), "too large") {
		t.Error("oversized image did not return a size error")
	}
	if reader.read > previewSizeLimit+1 {
		t.Errorf("read %d bytes, want at most %d", reader.read, previewSizeLimit+1)
	}
}
