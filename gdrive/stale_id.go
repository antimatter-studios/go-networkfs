package gdrive

import (
	"errors"
	"net/http"

	"github.com/antimatter-studios/go-networkfs/pkg/fsutil"
)

// withFreshIDs runs call, which resolves the given paths to IDs and uses them.
// A cached ID goes stale when another client replaces the file, or a folder
// above it, and Drive then answers 404. In that case the cached IDs of the
// paths are dropped and call runs once more.
//
// Drive changes nothing in a request it answers with 404, so call may write.
// It must not have a request that took effect before the one that failed.
func withFreshIDs[T any](m *gdriveMount, call func() (T, error), paths ...string) (T, error) {
	// Without a cached ID, call looked everything up itself.
	cached := m.anyCached(paths)
	result, err := call()
	if !cached || !isNotFoundAnswer(err) {
		return result, err
	}
	for _, path := range paths {
		for _, p := range withFolders(path) {
			m.cacheDelete(p)
		}
	}
	return call()
}

// withFreshIDsErr is withFreshIDs for a call that returns only an error.
func withFreshIDsErr(m *gdriveMount, call func() error, paths ...string) error {
	_, err := withFreshIDs(m, func() (struct{}, error) { return struct{}{}, call() }, paths...)
	return err
}

// isNotFoundAnswer reports whether Drive answered 404. A lookup that finds
// nothing also matches api.ErrNotFound, but it is an answer about the name,
// not about an ID.
func isNotFoundAnswer(err error) bool {
	var answer *APIError
	return errors.As(err, &answer) && answer.HTTPStatus() == http.StatusNotFound
}

func (m *gdriveMount) anyCached(paths []string) bool {
	for _, path := range paths {
		for _, p := range withFolders(path) {
			if _, ok := m.cacheGet(p); ok {
				return true
			}
		}
	}
	return false
}

// withFolders returns path and every folder above it except the root, whose
// ID never changes.
func withFolders(path string) []string {
	var all []string
	for p := fsutil.NormPath(path); p != "/"; p, _ = splitParent(p) {
		all = append(all, p)
	}
	return all
}
