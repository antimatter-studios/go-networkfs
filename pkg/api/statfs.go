package api

import "context"

// FSInfo reports the space on a mounted filesystem, in bytes, as the
// provider accounts for it.
type FSInfo struct {
	// Total is the filesystem's total size in bytes.
	Total uint64 `json:"total"`
	// Free is the space the provider reports free in bytes.
	Free uint64 `json:"free"`
	// Used is the space in use in bytes.
	Used uint64 `json:"used"`
	// Available is the space a caller may use in bytes. A provider that
	// does not distinguish it from Free reports Free.
	Available uint64 `json:"available"`
}

// StatFSer is an optional capability implemented by drivers whose server
// can report free space or a quota. The dispatcher type-asserts on it; a
// driver that does not implement it has StatFS refused with
// ErrNotSupported, never attempted.
type StatFSer interface {
	// StatFS returns the space on the filesystem holding path, as the
	// server reports it.
	StatFS(ctx context.Context, path string) (FSInfo, error)
}

// StatFS queries the space on the filesystem holding path through driver.
// It returns ErrNotSupported, having attempted nothing, when the driver
// does not implement StatFSer.
func StatFS(ctx context.Context, driver Driver, path string) (FSInfo, error) {
	querier, ok := driver.(StatFSer)
	if !ok {
		return FSInfo{}, ErrNotSupported
	}
	return querier.StatFS(ctx, path)
}
