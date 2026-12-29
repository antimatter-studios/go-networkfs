// ftp/confine.go - symlink-aware mount-root confinement for FTP.

package ftp

import (
	"os"
	"path"
	"strings"

	"github.com/antimatter-studios/go-networkfs/internal/pathconfine"
)

// resolveFTPPath confines requested to rootPath and resolves symlinks through
// the server's listing metadata (MLSD type facts or LIST link targets). A
// symlink whose target cannot be read is refused rather than followed.
type ftpReadDir func(string) ([]os.FileInfo, error)

func resolveFTPPath(p *pool, rootPath, requested string, followFinal bool) (string, error) {
	return resolveFTPPathWith(p.ReadDir, rootPath, requested, followFinal)
}

func resolveFTPPathWith(readDir ftpReadDir, rootPath, requested string, followFinal bool) (string, error) {
	return pathconfine.Resolve(rootPath, requested, followFinal, func(absPath string) (pathconfine.Entry, error) {
		return ftpEntryAtWith(readDir, absPath)
	})
}

func ftpEntryAt(p *pool, absPath string) (pathconfine.Entry, error) {
	return ftpEntryAtWith(p.ReadDir, absPath)
}

func ftpEntryAtWith(readDir ftpReadDir, absPath string) (pathconfine.Entry, error) {
	parent := path.Dir(absPath)
	name := path.Base(absPath)
	entries, err := readDir(parent)
	if err != nil {
		return pathconfine.Entry{}, err
	}
	for _, info := range entries {
		if info.Name() != name {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return pathconfine.Entry{Symlink: true, Target: ftpSymlinkTarget(info)}, nil
		}
		return pathconfine.Entry{Dir: info.IsDir()}, nil
	}
	return pathconfine.Entry{}, nil
}

// ftpSymlinkTarget extracts a symlink's target from the raw MLSD or LIST line
// goftp retains in Sys. MLSD servers commonly encode it as the type fact
// OS.unix=slink:<target>; LIST renders "name -> target".
func ftpSymlinkTarget(info os.FileInfo) string {
	raw, _ := info.Sys().(string)
	if strings.Contains(raw, "; ") {
		facts, _, _ := strings.Cut(raw, "; ")
		for _, fact := range strings.Split(facts, ";") {
			key, value, ok := strings.Cut(fact, "=")
			if !ok || !strings.EqualFold(key, "type") {
				continue
			}
			lower := strings.ToLower(value)
			for _, prefix := range []string{"os.unix=slink:", "os.unix=symlink:", "os.unix=slink=", "os.unix=symlink="} {
				if strings.HasPrefix(lower, prefix) {
					return value[len(prefix):]
				}
			}
			return ""
		}
		return ""
	}
	m := lsLine.FindStringSubmatch(raw)
	if m != nil && m[1] == "l" {
		if _, target, ok := strings.Cut(m[8], " -> "); ok {
			return target
		}
	}
	return ""
}
