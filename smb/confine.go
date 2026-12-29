// smb/confine.go - symlink-aware mount-root confinement for SMB.

package smb

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/antimatter-studios/go-networkfs/internal/pathconfine"
	smb2 "github.com/antimatter-studios/go-smb2-hirochachacha/v2"
)

// resolvePath confines requested to the mount root and resolves reparse-point
// symlinks using SMB Lstat/Readlink. A target that cannot be proven to stay
// inside the root is refused rather than followed.
type smbConfineFS interface {
	Lstat(name string) (os.FileInfo, error)
	Readlink(name string) (string, error)
}

func (m *smbMount) resolvePath(client smbConfineFS, requested string, followFinal bool) (string, error) {
	requested = strings.ReplaceAll(requested, "\\", "/")
	resolved, err := pathconfine.Resolve(m.rootPath, requested, followFinal, func(absPath string) (pathconfine.Entry, error) {
		rel := strings.TrimPrefix(absPath, "/")
		if rel == "" {
			return pathconfine.Entry{Dir: true}, nil
		}
		fi, err := client.Lstat(rel)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || os.IsNotExist(err) {
				return pathconfine.Entry{}, nil
			}
			return pathconfine.Entry{}, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			target, err := client.Readlink(rel)
			if err != nil {
				// Leave Target empty: Resolve refuses an unprovable link.
				return pathconfine.Entry{Symlink: true}, nil
			}
			target = strings.ReplaceAll(target, "\\", "/")
			if strings.HasPrefix(target, "//") || hasDrivePrefix(target) {
				return pathconfine.Entry{}, fmt.Errorf("%w: SMB symlink %q has an unprovable target %q", pathconfine.ErrEscape, absPath, target)
			}
			return pathconfine.Entry{Symlink: true, Target: target}, nil
		}
		return pathconfine.Entry{Dir: fi.IsDir()}, nil
	})
	if err != nil {
		return "", err
	}
	rel := strings.TrimPrefix(resolved, "/")
	if rel == "" || rel == "." {
		return ".", nil
	}
	return rel, nil
}

func hasDrivePrefix(p string) bool {
	if len(p) < 2 || p[1] != ':' {
		return false
	}
	c := p[0]
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

func (m *smbMount) resolvePathWithReconnect(name, requested string, followFinal bool) (string, error) {
	var resolved string
	err := m.withReconnect(name, func(client *smb2.Share) error {
		var err error
		resolved, err = m.resolvePath(client, requested, followFinal)
		return err
	})
	return resolved, err
}
