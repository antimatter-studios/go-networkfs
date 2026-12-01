package bodylimit

import (
	"io"
	"strings"
	"testing"
)

type repeatingReader struct{ read int }

func (r *repeatingReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	r.read += len(p)
	return len(p), nil
}

func TestExcerptStopsReadingAnOversizedDiagnostic(t *testing.T) {
	r := &repeatingReader{}
	data := Excerpt(r)
	if len(data) != Diagnostic || !strings.HasSuffix(string(data), omitted) {
		t.Fatal("diagnostic length or omission marker is wrong")
	}
	if r.read != Diagnostic+1 {
		t.Fatalf("read %d bytes, want %d", r.read, Diagnostic+1)
	}
}

func TestLimitRejectsOversizeAndAllowsExactSize(t *testing.T) {
	for _, size := range []int{8, 9} {
		r := Limit(io.NopCloser(strings.NewReader(strings.Repeat("x", size))), 8)
		data, err := io.ReadAll(r)
		if len(data) != 8 || (err != nil) != (size > 8) {
			t.Errorf("size %d: read %d bytes, error %v", size, len(data), err)
		}
	}
}

func TestReadRejectsOversizeAndAllowsExactSize(t *testing.T) {
	r := &repeatingReader{}
	if _, err := Read(r, 8); err == nil || r.read != 9 {
		t.Fatalf("oversized read consumed %d bytes, error %v", r.read, err)
	}
	if got, err := Read(strings.NewReader("exact"), 5); string(got) != "exact" || err != nil {
		t.Fatalf("exact-size read returned %q, error %v", got, err)
	}
}

func TestMetadataReaderBoundsRawBytes(t *testing.T) {
	r := &repeatingReader{}
	n, err := io.Copy(io.Discard, MetadataReader(r))
	if n != Metadata || r.read != Metadata || err != nil {
		t.Fatalf("metadata read = %d, source = %d, error %v", n, r.read, err)
	}
}
