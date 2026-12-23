package ftp

import (
	"bufio"
	"fmt"
	"strings"
	"time"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/antimatter-studios/goftp"
)

// errMissingDir is the error for listing a directory that does not exist.
func errMissingDir(path string) error {
	return fmt.Errorf("ftp: list %s: %w", path, api.ErrNotFound)
}

// missing is dirMissing on a connection of its own, which it opens and logs
// in, because goftp's pooled ones cannot change directory. It is false when
// the connection cannot be made: the empty listing was a success.
func (p *pool) missing(dir string) bool {
	if strings.Trim(dir, "/") == "" {
		return false
	}
	gone := false
	_ = p.do(func(client *goftp.Client) error {
		raw, err := client.OpenRawConn()
		if err != nil {
			return err
		}
		defer func() { _ = raw.Close() }()
		gone = dirMissing(raw, dir)
		return nil
	})
	return gone
}

// dirMissing reports whether dir, whose listing succeeded with no entries, is
// known not to exist. Some servers, vsftpd among them, answer so for an empty
// directory, a missing one, and one they may not read.
//
// A directory the server enters exists, which costs an empty directory one
// command. One it refuses is missing or closed to this user, and only the
// listing of its parent tells which. A refused parent is looked up the same
// way: when it is missing, so is dir. Wherever the answers settle nothing the
// result is false, so a directory that exists is not called missing.
//
// It changes raw's working directory.
func dirMissing(raw goftp.RawConn, dir string) bool {
	name := ""
	for {
		code, _, err := raw.SendCommand("CWD %s", dir)
		if err != nil {
			return false
		}
		if code/100 == 2 {
			return name != "" && lacksEntry(raw, name)
		}
		if code != 550 {
			return false
		}
		trimmed := strings.TrimRight(dir, "/")
		slash := strings.LastIndex(trimmed, "/")
		name = trimmed[slash+1:]
		if name == "" || name == "." || name == ".." {
			return false
		}
		dir = trimmed[:slash+1]
		if dir == "" {
			dir = "." // the mount's root is relative to the login directory
		}
	}
}

// lacksEntry reports whether raw's working directory is known to hold no entry
// called name. Servers leave dotfiles out of a listing unless asked with -a,
// and list a directory they cannot read as empty. A listing that holds "."
// was read, and with dotfiles; any other proves nothing.
func lacksEntry(raw goftp.RawConn, name string) bool {
	getData, err := raw.PrepareDataConn()
	if err != nil {
		return false
	}
	if code, _, err := raw.SendCommand("LIST -a"); err != nil || code/100 != 1 {
		return false
	}
	data, err := getData()
	if err != nil {
		return false
	}
	defer func() { _ = data.Close() }()

	complete := false
	lines := bufio.NewScanner(data)
	for lines.Scan() {
		entry, err := parseLIST(lines.Text(), time.UTC)
		if err != nil {
			return false
		}
		if entry == nil {
			continue
		}
		if entry.name == "." {
			complete = true
		}
		// The server may ignore case, and parseLIST drops leading spaces.
		if strings.EqualFold(strings.TrimSpace(entry.name), strings.TrimSpace(name)) {
			return false
		}
	}
	if lines.Err() != nil || !complete {
		return false
	}
	_ = data.Close()
	code, _, err := raw.ReadResponse()
	return err == nil && code/100 == 2
}
