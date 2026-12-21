package fsutil

import (
	"context"
	"errors"
	"iter"
	"path"
	"strings"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// Walk and Glob list each directory whole and Glob gathers every match. The
// functions here are their streaming forms: they list through
// api.ListDirFunc, so against a driver that lists a page at a time they hold
// a page for each level of the tree they are in, however many entries it has,
// and stopping early requests no further page.
//
// They visit entries in the order the backend lists them. Cancelling ctx ends
// them with ctx.Err().

// errStop ends a listing because the caller wants no more.
var errStop = errors.New("stop listing")

// callerError carries an error a callback returned out through the driver,
// so it is never mistaken for a failure of the listing.
type callerError struct{ err error }

func (e *callerError) Error() string { return e.err.Error() }
func (e *callerError) Unwrap() error { return e.err }

// Entries iterates over the directory at path. A failure to list it is
// yielded once, last, with a zero FileInfo: entries before it are real, and
// the directory has not been listed whole.
func Entries(ctx context.Context, d api.Driver, mountID int, path string) iter.Seq2[api.FileInfo, error] {
	return func(yield func(api.FileInfo, error) bool) {
		stopped := false
		err := api.ListDirFunc(ctx, d, mountID, path, func(entry api.FileInfo) error {
			if !yield(entry, nil) {
				stopped = true
				return errStop
			}
			return nil
		})
		if err != nil && !stopped {
			yield(api.FileInfo{}, err)
		}
	}
}

// WalkStream is Walk over listings that arrive a page at a time: root first,
// then every entry under it, each directory before its contents. fn's SkipDir
// on a directory skips its contents, and any other error ends the walk and is
// returned.
//
// A directory that cannot be listed, or whose listing fails part-way, is
// reported to fn a second time with the error, after whatever was already
// visited under it. Returning nil or SkipDir carries on with its siblings. A
// cancelled ctx is returned without being offered to fn.
func WalkStream(ctx context.Context, d api.Driver, mountID int, root string, fn WalkFunc) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := d.Stat(context.Background(), mountID, root)
	if err != nil {
		return fn(root, api.FileInfo{Path: root}, err)
	}
	return walkStream(ctx, d, mountID, info, fn)
}

func walkStream(ctx context.Context, d api.Driver, mountID int, info api.FileInfo, fn WalkFunc) error {
	if err := fn(info.Path, info, nil); err != nil {
		if errors.Is(err, SkipDir) && info.IsDir {
			return nil
		}
		return err
	}
	if !info.IsDir {
		return nil
	}

	err := api.ListDirFunc(ctx, d, mountID, info.Path, func(entry api.FileInfo) error {
		if entry.Path == "" {
			entry.Path = joinPath(info.Path, entry.Name)
		}
		if err := walkStream(ctx, d, mountID, entry, fn); err != nil {
			return &callerError{err}
		}
		return nil
	})
	var fromBelow *callerError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &fromBelow):
		return fromBelow.err
	case ctx.Err() != nil:
		return ctx.Err()
	}
	if answer := fn(info.Path, info, err); answer != nil && !errors.Is(answer, SkipDir) {
		return answer
	}
	return nil
}

// WalkSeq iterates over root and everything under it, as WalkStream visits
// them. A directory that fails to list is yielded again with the error, and
// the iteration carries on; a cancelled ctx is yielded last. Breaking out of
// the loop stops all listing.
func WalkSeq(ctx context.Context, d api.Driver, mountID int, root string) iter.Seq2[api.FileInfo, error] {
	return func(yield func(api.FileInfo, error) bool) {
		err := WalkStream(ctx, d, mountID, root, func(_ string, info api.FileInfo, err error) error {
			if !yield(info, err) {
				return errStop
			}
			return nil
		})
		if err != nil && !errors.Is(err, errStop) {
			yield(api.FileInfo{}, err)
		}
	}
}

// GlobSeq iterates over the paths under root that Glob would return for
// pattern, as they are found. Without "**/" only root itself is listed.
//
// Unlike Glob, which passes over a directory it cannot list, it yields that
// failure, with an empty path, and carries on. A malformed pattern is yielded
// before anything is listed.
func GlobSeq(ctx context.Context, d api.Driver, mountID int, root, pattern string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		matchPat, recursive := strings.CutPrefix(pattern, "**/")
		if _, err := path.Match(matchPat, ""); err != nil {
			yield("", err)
			return
		}
		matches := func(info api.FileInfo) bool {
			ok, err := path.Match(matchPat, info.Name)
			return err == nil && ok && info.Name != ""
		}
		if !recursive {
			root := normaliseRoot(root)
			for entry, err := range Entries(ctx, d, mountID, root) {
				if err != nil {
					yield("", err)
					return
				}
				if entry.Path == "" {
					entry.Path = joinPath(root, entry.Name)
				}
				if matches(entry) && !yield(entry.Path, nil) {
					return
				}
			}
			return
		}
		for info, err := range WalkSeq(ctx, d, mountID, root) {
			switch {
			case err != nil:
				if !yield("", err) {
					return
				}
			case matches(info) && !yield(info.Path, nil):
				return
			}
		}
	}
}
