// Package uploadbuffer stages a close-to-commit upload with bounded memory.
package uploadbuffer

import (
	"bytes"
	"errors"
	"io"
	"os"
)

const memoryLimit = 64 << 10

// Buffer is ready to use at its zero value. Every writer must call Finish
// once, even after a failed write, to discard any temporary file.
type Buffer struct {
	memory []byte
	file   *os.File
	size   int64
	err    error
}

func (b *Buffer) Write(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if b.file == nil && len(p) <= memoryLimit-len(b.memory) {
		b.memory = append(b.memory, p...)
		b.size += int64(len(p))
		return len(p), nil
	}
	if b.file == nil {
		b.file, b.err = os.CreateTemp("", "networkfs-upload-*")
		if b.err != nil {
			return 0, b.err
		}
		if _, b.err = b.file.Write(b.memory); b.err != nil {
			return 0, b.err
		}
		b.memory = nil
	}
	n, err := b.file.Write(p)
	b.size += int64(n)
	b.err = err
	return n, err
}

// Discard releases the staging buffer without uploading it. A staging write
// error is of no account to an upload that is being abandoned.
func (b *Buffer) Discard() error {
	b.err = nil
	return b.Finish(func(*io.SectionReader) error { return nil })
}

// Finish invokes upload with a seekable payload, then releases the staging
// buffer. A staging write error prevents the remote upload from starting.
func (b *Buffer) Finish(upload func(*io.SectionReader) error) (err error) {
	defer func() { b.memory = nil }()
	var payload io.ReaderAt = bytes.NewReader(b.memory)
	if b.file != nil {
		defer func() {
			err = errors.Join(err, b.file.Close(), os.Remove(b.file.Name()))
			b.file = nil
		}()
		payload = b.file
	}
	if b.err != nil {
		return b.err
	}
	return upload(io.NewSectionReader(payload, 0, b.size))
}
