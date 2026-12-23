package ftp

import (
	"errors"
	"os"
	"path"
	"strings"

	"github.com/antimatter-studios/go-networkfs/internal/sentinel"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/antimatter-studios/goftp"
)

// presence is what the server's listings say about a path.
type presence int

const (
	unknown presence = iota
	present
	absent
)

// mapMissing makes err match api.ErrNotFound when it refuses a request
// because absPath does not exist. refusals are earlier replies to the same
// request. Any other error is returned as it is.
//
// FTP has no reply for a missing file: 550 also means that access was denied
// or that a directory is not empty. So the directory that would hold absPath
// is listed. Where that does not settle it, every reply has to say in words
// that the path is missing.
func (p *pool) mapMissing(err error, absPath string, refusals ...error) error {
	if code, _ := reply(err); !refusesPath(code) {
		return err
	}
	switch lookUp(p.ReadDir, absPath) {
	case present:
		return err
	case unknown:
		for _, refusal := range append(refusals, err) {
			if !saysMissing(refusal, absPath) {
				return err
			}
		}
	}
	return sentinel.Wrap(err, api.ErrNotFound)
}

// mapStatMissing is mapMissing for Stat. Without MLST the client lists the
// parent itself, and its error for a name it did not find has no reply code.
func (p *pool) mapStatMissing(err error, absPath string) error {
	var library goftp.Error
	if errors.As(err, &library) && library.Code() == 0 && !library.Temporary() {
		if _, parentErr := statViaParent(p, absPath); errors.Is(parentErr, os.ErrNotExist) {
			return sentinel.Wrap(err, api.ErrNotFound)
		}
		return err
	}
	return p.mapMissing(err, absPath)
}

// reply returns the server's reply in err, or 0 when there is none.
func reply(err error) (code int, text string) {
	var library goftp.Error
	if errors.As(err, &library) {
		return library.Code(), library.Message()
	}
	var own *replyError
	if errors.As(err, &own) {
		return own.code, own.msg
	}
	return 0, ""
}

// refusesPath reports whether a reply code can mean a missing path: file
// unavailable (450, 550), and 551, which some servers send for RETR.
func refusesPath(code int) bool { return code == 450 || code == 550 || code == 551 }

// lookUp looks for absPath in the listing of its parent. A server may leave
// dotfiles out of a listing, and may list a directory it cannot read, or
// that does not exist, as empty; neither shows that absPath is missing. A
// missing parent does.
func lookUp(readDir func(string) ([]os.FileInfo, error), absPath string) presence {
	absPath = path.Clean("/" + absPath)
	if absPath == "/" {
		return present
	}
	parent, name := path.Dir(absPath), path.Base(absPath)
	entries, err := readDir(parent)
	if err != nil {
		if code, _ := reply(err); !refusesPath(code) {
			return unknown
		}
	}
	for _, entry := range entries {
		// The server may ignore case.
		if strings.EqualFold(entry.Name(), name) {
			return present
		}
	}
	if len(entries) > 0 && !strings.HasPrefix(name, ".") {
		return absent
	}
	if len(entries) == 0 && lookUp(readDir, parent) == absent {
		return absent
	}
	return unknown
}

// saysMissing reports whether the words of the reply in err say that absPath
// does not exist. The path itself, which servers repeat, is not read.
func saysMissing(err error, absPath string) bool {
	_, text := reply(err)
	for _, name := range []string{absPath, path.Clean(absPath), path.Base(absPath)} {
		text = strings.ReplaceAll(text, name, "")
	}
	text = strings.ToLower(text)
	if strings.Contains(text, "denied") {
		return false
	}
	for _, words := range []string{"no such file", "not found", "not exist", "cannot find"} {
		if strings.Contains(text, words) {
			return true
		}
	}
	return false
}
