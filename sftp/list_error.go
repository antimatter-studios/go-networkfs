package sftp

import (
	"errors"
	"fmt"
	"os"
)

// notDirectory turns the "no such file" answer a server gives when a regular
// file is opened as a directory into an error that says so. OpenSSH answers
// SSH_FX_NO_SUCH_FILE for both a missing path and a file used as a directory,
// which pkg/sftp reports as os.ErrNotExist, so stat asks which one it is.
func notDirectory(err error, absPath, shownPath string, stat func(string) (os.FileInfo, error)) error {
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fi, statErr := stat(absPath)
	if statErr != nil || fi.IsDir() {
		return err
	}
	return fmt.Errorf("sftp: %q is not a directory", shownPath)
}
