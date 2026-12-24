package api

import (
	"context"
	"errors"
	"fmt"
)

type awaitResult[T any] struct {
	value T
	err   error
}

// Await runs fn and waits for it or for ctx to end, whichever happens first.
// A cancelled or expired context returns an error wrapping ctx.Err() without
// waiting for fn, so a hung remote client call cannot hold a caller.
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
	done := make(chan awaitResult[T], 1)
	go func() {
		v, err := fn()
		done <- awaitResult[T]{value: v, err: err}
	}()
	select {
	case r := <-done:
		return r.value, r.err
	case <-ctx.Done():
		var zero T
		return zero, fmt.Errorf("%w", ctx.Err())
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
