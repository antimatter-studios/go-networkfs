// Package bodylimit bounds reads of metadata and display payloads.
package bodylimit

import (
	"fmt"
	"io"
)

const (
	Diagnostic = 64 << 10
	Thumbnail  = 8 << 20
	Metadata   = 16 << 20
)

const omitted = "\n[response truncated]"

// Read reads one byte past the budget to distinguish a complete response
// from a truncated response.
func Read(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("payload too large (over %d bytes)", limit)
	}
	return data, err
}

// Excerpt returns a bounded prefix suitable for displaying an error body.
func Excerpt(r io.Reader) []byte {
	data, _ := io.ReadAll(io.LimitReader(r, Diagnostic+1))
	if len(data) > Diagnostic {
		data = append(data[:Diagnostic-len(omitted)], omitted...)
	}
	return data
}

// MetadataReader lets JSON decoders stream a single metadata response while
// limiting the total input they can retain. An oversized value fails decoding.
func MetadataReader(r io.Reader) io.Reader {
	return io.LimitReader(r, Metadata)
}

// Limit wraps a response body that a dependency consumes in full. Reading
// beyond limit returns an error, and Close still closes the original body.
func Limit(r io.ReadCloser, limit int64) io.ReadCloser {
	return &limitedBody{ReadCloser: r, left: limit}
}

type limitedBody struct {
	io.ReadCloser
	left int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.left == 0 {
		n, err := b.ReadCloser.Read(p[:1])
		if n > 0 {
			return 0, fmt.Errorf("response body too large")
		}
		return 0, err
	}
	n, err := b.ReadCloser.Read(p[:min(int64(len(p)), b.left)])
	b.left -= int64(n)
	return n, err
}
