package sftp

import (
	"errors"
	"os"

	"github.com/antimatter-studios/go-networkfs/internal/sentinel"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// mapMissing makes err match api.ErrNotFound when the server says one of
// paths does not exist. Any other error is returned as it is.
//
// "No such file" alone does not settle it: OpenSSH also gives that answer
// when a file is used as a directory. So stat, the client's Stat, or its
// Lstat for an operation on a link itself, asks about each path.
func mapMissing(err error, stat func(string) (os.FileInfo, error), paths ...string) error {
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, path := range paths {
		if _, statErr := stat(path); errors.Is(statErr, os.ErrNotExist) {
			return sentinel.Wrap(err, api.ErrNotFound)
		}
	}
	return err
}
