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

// Entry is what a protocol listing says about one path component.
type Entry struct {
	// Symlink is true when the component is a symbolic link and must be
	// resolved rather than used directly.
	Symlink bool
	// Dir is true for a real directory (not a symlink).
	Dir bool
	// Target is the symlink target as the server reported it. It is required
	// whenever Symlink is true and the link is followed; an empty target
	// means the server did not expose enough to prove containment.
	Target string
}

// Lookup describes the component at an absolute path. A missing component is
// Entry{} with a nil error; operations on a missing leaf are left to the
// server to report as not found.
type Lookup func(absPath string) (Entry, error)

// Resolve confines requested to root and then resolves symbolic links in
// every component using look, refusing a link whose target leaves root.
// When followFinal is false the last component is not followed, so removing
// or renaming a symlink acts on the link itself.
func Resolve(root, requested string, followFinal bool, look Lookup) (string, error) {
	lexical, err := Confine(root, requested)
	if err != nil {
		return "", err
	}
	cleanRoot := NormalizeRoot(root)
	return resolveUnderRoot(cleanRoot, lexical, followFinal, look, 0)
}

func resolveUnderRoot(root, abs string, followFinal bool, look Lookup, depth int) (string, error) {
	if depth > 40 {
		return "", fmt.Errorf("%w: too many levels of symbolic links resolving %q", ErrEscape, abs)
	}
	abs = path.Clean(abs)
	if !withinRoot(root, abs) {
		return "", fmt.Errorf("%w: %q resolves outside %q", ErrEscape, abs, root)
	}
	if abs == root {
		return root, nil
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(abs, root), "/")
	parts := strings.Split(rel, "/")
	cur := root
	for i, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return "", fmt.Errorf("%w: %q escapes %q", ErrEscape, abs, root)
		}
		cand := path.Join(cur, part)
		last := i == len(parts)-1
		if last && !followFinal {
			return cand, nil
		}
		entry, err := look(cand)
		if err != nil {
			return "", err
		}
		if entry.Symlink {
			if entry.Target == "" {
				return "", fmt.Errorf("%w: symlink %q has no target the server can prove", ErrEscape, cand)
			}
			target := entry.Target
			var next string
			if strings.HasPrefix(target, "/") {
				next = path.Clean(target)
			} else {
				next = path.Join(path.Dir(cand), target)
			}
			if !withinRoot(root, next) {
				return "", fmt.Errorf("%w: symlink %q -> %q escapes %q", ErrEscape, cand, target, root)
			}
			rest := append([]string{next}, parts[i+1:]...)
			return resolveUnderRoot(root, path.Join(rest...), followFinal, look, depth+1)
		}
		if !last && !entry.Dir {
			// A non-directory component with remaining parts: let the server
			// report the type error on the lexical path.
			return abs, nil
		}
		cur = cand
	}
	return cur, nil
}

func withinRoot(root, abs string) bool {
	if root == "/" {
		return strings.HasPrefix(abs, "/")
	}
	return abs == root || strings.HasPrefix(abs, root+"/")
}
