package uploadbuffer

import (
	"bytes"
	"errors"
	"io"
	"os"
	"testing"
)

func TestLargeUploadSpillsAndCleansUp(t *testing.T) {
	var b Buffer
	chunk := bytes.Repeat([]byte{0xa5}, 32<<10)
	const total = 8 << 20
	for written := 0; written < total; written += len(chunk) {
		if n, err := b.Write(chunk); n != len(chunk) || err != nil {
			t.Fatalf("write = %d, %v", n, err)
		}
		if len(b.memory) > memoryLimit {
			t.Fatal("buffer exceeded memory limit")
		}
	}
	if b.file == nil || len(b.memory) != 0 {
		t.Fatal("large payload was not spilled")
	}
	name := b.file.Name()
	uploadErr := errors.New("remote failure")
	err := b.Finish(func(r *io.SectionReader) error {
		if r.Size() != total {
			t.Errorf("payload size = %d, want %d", r.Size(), total)
		}
		got := make([]byte, len(chunk))
		for pos := 0; pos < total; pos += len(chunk) {
			if _, err := io.ReadFull(r, got); err != nil || !bytes.Equal(got, chunk) {
				t.Fatalf("payload at %d: %v", pos, err)
			}
		}
		return uploadErr
	})
	if !errors.Is(err, uploadErr) {
		t.Errorf("close error = %v, want %v", err, uploadErr)
	}
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Errorf("temporary file still exists: %v", err)
	}
}

func TestStagingFailurePreventsUpload(t *testing.T) {
	var b Buffer
	if _, err := b.Write(make([]byte, memoryLimit+1)); err != nil {
		t.Fatal(err)
	}
	name := b.file.Name()
	if err := b.file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write([]byte("fail")); err == nil {
		t.Fatal("write to closed staging file succeeded")
	}
	if err := b.Finish(func(*io.SectionReader) error {
		t.Error("attempted to upload a partial file")
		return nil
	}); err == nil {
		t.Error("close lost the staging error")
	}
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Errorf("temporary file still exists: %v", err)
	}
}
