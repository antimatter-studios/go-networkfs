package api

import (
	"context"
	"errors"
	"fmt"
	"io"
)

type awaitResult[T any] struct {
	value T
	err   error
}

// Await runs fn and waits for it or for ctx to end, whichever happens first.
// A cancelled or expired context returns an error wrapping ctx.Err() without
// waiting for fn, so a hung remote client call cannot hold a caller.
//
// A file that fn opens after that is closed, or aborted if it is a writer that
// can be, because the caller never sees it. A value is either returned or
// closed, never both, even when fn and ctx end together.
func Await[T any](ctx context.Context, fn func() (T, error)) (T, error) {
	if err := ctx.Err(); err != nil {
		var zero T
		return zero, fmt.Errorf("%w", err)
	}
	return race(ctx, fn)
}

// race is Await for an fn that must run even if ctx has already ended,
// because it releases something.
func race[T any](ctx context.Context, fn func() (T, error)) (T, error) {
	// Unbuffered, so that a result is handed over only while race is here to
	// return it.
	done := make(chan awaitResult[T])
	abandoned := make(chan struct{})
	go func() {
		v, err := fn()
		select {
		case done <- awaitResult[T]{value: v, err: err}:
		case <-abandoned:
			if err == nil {
				discard(v)
			}
		}
	}()
	select {
	case r := <-done:
		return r.value, r.err
	case <-ctx.Done():
		close(abandoned)
		var zero T
		return zero, fmt.Errorf("%w", ctx.Err())
	}
}

// discard ends a file nobody will use, without publishing it. Any other value
// holds nothing open.
func discard(value any) {
	switch file := value.(type) {
	case io.WriteCloser:
		_ = AbortWrite(file)
	case io.Closer:
		_ = file.Close()
	}
}

// AwaitErr is Await for an operation that returns only an error.
func AwaitErr(ctx context.Context, fn func() error) error {
	_, err := Await(ctx, func() (struct{}, error) {
		return struct{}{}, fn()
	})
	return err
}

// IsContextError reports whether err is a cancellation or deadline error.
func IsContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
