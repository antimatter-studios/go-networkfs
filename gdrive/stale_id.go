package gdrive

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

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

// cachedIDFits asks Drive whether id still names path under parentID. A file
// can still answer for its ID after another client trashed, moved or renamed
// it, so the location fields decide whether the cached ID may still be used.
// A 404 means the ID is gone and does not fit either.
func (m *gdriveMount) cachedIDFits(ctx context.Context, path, id, parentID string) (bool, error) {
	meta, err := m.apiGET(ctx, fmt.Sprintf(
		m.driveBase+"/files/%s?fields=trashed,name,parents", url.PathEscape(id)))
	if err != nil {
		if isNotFoundAnswer(err) {
			return false, nil
		}
		return false, err
	}
	if trashed, _ := meta["trashed"].(bool); trashed {
		return false, nil
	}
	if name, ok := meta["name"].(string); ok && name != "" {
		_, want := splitParent(path)
		if name != want {
			return false, nil
		}
	}
	if parents, ok := meta["parents"].([]interface{}); ok {
		found := false
		for _, parent := range parents {
			if s, ok := parent.(string); ok && s == parentID {
				found = true
				break
			}
		}
		if !found {
			return false, nil
		}
	}
	return true, nil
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
