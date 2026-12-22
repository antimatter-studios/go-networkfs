package api

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

type checksumDriver struct {
	fakeDriver
	sum   string
	err   error
	path  string
	algo  string
	calls int
}

func (d *checksumDriver) Checksum(ctx context.Context, path, algo string) (string, error) {
	d.calls++
	d.path = path
	d.algo = algo
	return d.sum, d.err
}

var _ Checksumer = (*checksumDriver)(nil)

func TestChecksumCapabilityUnsupported(t *testing.T) {
	d := &fakeDriver{}
	if _, ok := any(d).(Checksumer); ok {
		t.Fatal("fakeDriver unexpectedly implements Checksumer")
	}
	if _, err := Checksum(context.Background(), d, "/f", "SHA-256"); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("Checksum on unsupported driver = %v, want ErrNotSupported", err)
	}
}

func TestChecksumCapabilityDispatch(t *testing.T) {
	const want = "b94d27b9934d3e08a52e52d7da7dabfac484efe37a5380ee9088f7ace2efcde9"
	d := &checksumDriver{sum: want}

	got, err := Checksum(context.Background(), d, "/dir/f", "SHA-256")
	if err != nil {
		t.Fatalf("Checksum: %v", err)
	}
	if got != want {
		t.Errorf("Checksum = %q, want %q", got, want)
	}
	if d.calls != 1 || d.path != "/dir/f" || d.algo != "SHA-256" {
		t.Errorf("calls = %d path = %q algo = %q", d.calls, d.path, d.algo)
	}
}

func TestChecksumCapabilityKeepsUnsupportedAlgorithm(t *testing.T) {
	d := &checksumDriver{err: fmt.Errorf("%w: CRC32", ErrUnsupportedAlgorithm)}
	if _, err := Checksum(context.Background(), d, "/f", "CRC32"); !errors.Is(err, ErrUnsupportedAlgorithm) {
		t.Fatalf("Checksum = %v, want ErrUnsupportedAlgorithm", err)
	}
}
