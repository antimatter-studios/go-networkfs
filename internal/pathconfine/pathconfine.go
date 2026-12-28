// Package pathconfine keeps user-supplied paths inside a driver's configured root.
package pathconfine

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// ErrEscape reports a path that would leave the configured mount root.
var ErrEscape = errors.New("path escapes the mount root")

// NormalizeRoot returns root as an absolute slash-separated path.
func NormalizeRoot(root string) string {
	if root == "" {
		return "/"
	}
	return path.Clean("/" + strings.TrimPrefix(root, "/"))
}

// Confine resolves requested relative to root and refuses any path that would
// leave root after cleaning. The result is an absolute path under root.
func Confine(root, requested string) (string, error) {
	if strings.ContainsRune(requested, '\x00') {
		return "", fmt.Errorf("%w: %q contains a NUL byte", ErrEscape, requested)
	}
	cleanRoot := NormalizeRoot(root)
	combined := path.Clean(cleanRoot + "/" + strings.TrimLeft(requested, "/"))
	if cleanRoot != "/" && combined != cleanRoot && !strings.HasPrefix(combined, cleanRoot+"/") {
		return "", fmt.Errorf("%w: %q resolves to %q outside %q", ErrEscape, requested, combined, cleanRoot)
	}
	return combined, nil
}
