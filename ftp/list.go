// ftp/list.go - Listing a directory as its data connection arrives.
//
// goftp's ReadDir reads the whole MLSD or LIST answer into memory before it
// returns. ListDirFunc sends the command itself, on a control connection of
// its own, and hands each line over as it is read (api.DirStreamer). The
// lines are read as goftp reads them; that the two agree is tested.

package ftp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/antimatter-studios/go-networkfs/internal/observe"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/antimatter-studios/goftp"
)

var _ api.DirStreamer = (*FTPDriver)(nil)

// listing is one directory entry as a listing line describes it.
type listing struct {
	name  string
	dir   bool
	size  int64
	mtime time.Time
}

// errListLine is a line of a listing that cannot be read.
var errListLine = errors.New("ftp: unreadable listing line")

// replyError is a reply the server should not have given.
type replyError struct {
	command string
	code    int
	msg     string
}

func (e *replyError) Error() string {
	return fmt.Sprintf("ftp: %s: %d %s", e.command, e.code, e.msg)
}

// notSupported is a reply refusing a command the server does not have, as
// goftp reads one.
func notSupported(code int) bool { return code == 500 || code == 502 }

// openListing sends cmd on a control connection of its own, and returns the
// connection with the data connection the answer arrives on. A refusal is a
// *replyError.
func openListing(client *goftp.Client, cmd string) (goftp.RawConn, net.Conn, error) {
	raw, err := client.OpenRawConn()
	if err != nil {
		return nil, nil, err
	}
	getData, err := raw.PrepareDataConn()
	if err != nil {
		_ = raw.Close()
		return nil, nil, err
	}
	code, msg, err := raw.SendCommand("%s", cmd)
	if err == nil && code/100 != 1 {
		err = &replyError{command: cmd, code: code, msg: msg}
	}
	if err != nil {
		_ = raw.Close()
		return nil, nil, err
	}
	data, err := getData()
	if err != nil {
		_ = raw.Close()
		return nil, nil, err
	}
	return raw, data, nil
}

// ListDirFunc implements api.DirStreamer: each line of the listing is handed
// over as the data connection delivers it. Servers without MLSD are listed
// with LIST. A connection lost before the listing starts is made again; one
// lost later fails the listing, which cannot resume where it was. Stopping
// early closes the listing's connections, which tells the server to stop.
func (d *FTPDriver) ListDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
	return observe.List(&d.observed, path, yield, func(yield func(api.FileInfo) error) error {
		return d.listDirFunc(ctx, path, yield)
	})
}

func (d *FTPDriver) listDirFunc(ctx context.Context, path string, yield func(api.FileInfo) error) error {
	done, yield := d.log.Load().TimeListing(yield)
	defer done()
	current, rootPath := d.current()
	if current == nil {
		return api.ErrNotConnected
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var absPath string
	var raw goftp.RawConn
	var data net.Conn
	var parse func(string) (*listing, error)
	err := d.withReconnect("list_dir", current, func(p *pool) error {
		// The pool's slot is held only to open the connection, which goftp
		// does not count against it, so a nested listing never waits for
		// the one around it.
		return p.mapMissing(p.do(func(client *goftp.Client) error {
			var err error
			absPath, err = resolveFTPPathWith(client.ReadDir, rootPath, path, true)
			if err != nil {
				return err
			}
			if !p.noMLSD.Load() {
				raw, data, err = openListing(client, "MLSD "+absPath)
				var refused *replyError
				if !errors.As(err, &refused) || !notSupported(refused.code) {
					parse = parseMLSD
					return err
				}
				p.noMLSD.Store(true)
			}
			loc := p.config.ServerLocation
			if loc == nil {
				loc = time.UTC
			}
			parse = func(line string) (*listing, error) { return parseLIST(line, loc) }
			raw, data, err = openListing(client, "LIST "+absPath)
			return err
		}), absPath)
	})
	if err != nil {
		return err
	}
	defer func() { _ = raw.Close() }()
	defer func() { _ = data.Close() }()

	prefix := path
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	empty := true
	lines := bufio.NewScanner(data)
	for lines.Scan() {
		entry, err := parse(lines.Text())
		if err != nil {
			return err
		}
		if entry == nil || entry.name == "." || entry.name == ".." {
			continue
		}
		empty = false
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := yield(api.FileInfo{
			Name:    entry.name,
			Path:    prefix + entry.name,
			IsDir:   entry.dir,
			Size:    entry.size,
			ModTime: entry.mtime.Unix(),
		}); err != nil {
			return err
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}
	_ = data.Close()
	code, msg, err := raw.ReadResponse()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	if code/100 != 2 {
		return &replyError{command: "listing", code: code, msg: msg}
	}
	if empty && dirMissing(raw, absPath) {
		return errMissingDir(path)
	}
	return nil
}

// parseMLSD reads one MLSD line, "type=file;size=12;modify=20150216084148; name",
// as goftp's parseMLST does. A blank line, and the directory's own and
// parent's entries, are no entry.
func parseMLSD(line string) (*listing, error) {
	if strings.TrimSpace(line) == "" {
		return nil, nil
	}
	parts := strings.Split(line, "; ")
	if len(parts) != 2 {
		return nil, fmt.Errorf("%w: %q", errListLine, line)
	}
	facts := map[string]string{}
	for _, fact := range strings.Split(parts[0], ";") {
		key, value, ok := strings.Cut(fact, "=")
		if !ok {
			return nil, fmt.Errorf("%w: %q", errListLine, line)
		}
		facts[strings.ToLower(key)] = strings.ToLower(value)
	}
	typ := facts["type"]
	switch typ {
	case "":
		return nil, fmt.Errorf("%w: no type: %q", errListLine, line)
	case "cdir", "pdir", ".", "..":
		return nil, nil
	}
	entry := &listing{name: filepath.Base(parts[1]), dir: typ == "dir"}
	var err error
	switch {
	case facts["size"] != "":
		entry.size, err = strconv.ParseInt(facts["size"], 10, 64)
	case entry.dir && facts["sizd"] != "":
		entry.size, err = strconv.ParseInt(facts["sizd"], 10, 64)
	case typ == "file":
		err = errors.New("no size")
	}
	if err == nil {
		entry.mtime, err = time.ParseInLocation("20060102150405", facts["modify"], time.UTC)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v: %q", errListLine, err, line)
	}
	return entry, nil
}

// The ls-style line and Microsoft FTP Service line goftp's parseLIST reads.
var (
	lsLine  = regexp.MustCompile(`^\s*(\S)(\S{3})(\S{3})(\S{3})(?:\s+\S+){3}\s+(\d+)\s+(\w+\s+\d+)\s+([\d:]+)\s+(.+)$`)
	dosLine = regexp.MustCompile(`^\s*(\d{2}-\d{2}-(?:\d{4}|\d{2}))\s+(\d{1,2}:\d{2}(?:AM|PM))\s+(?:(<DIR>)|(\d+))\s+(.+?)\s*$`)
)

// parseLIST reads one LIST line as goftp's parseLIST does, in loc.
func parseLIST(line string, loc *time.Location) (*listing, error) {
	if strings.HasPrefix(line, "total ") {
		return nil, nil
	}
	if m := lsLine.FindStringSubmatch(line); m != nil {
		name := m[8]
		if m[1] == "l" {
			name, _, _ = strings.Cut(name, " -> ")
		}
		size, err := strconv.ParseUint(m[5], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: %v: %q", errListLine, err, line)
		}
		var mtime time.Time
		if strings.Contains(m[7], ":") {
			mtime, err = time.ParseInLocation("Jan _2 15:04", m[6]+" "+m[7], loc)
			if err == nil {
				now := time.Now()
				year := now.Year()
				if mtime.Month() > now.Month() {
					year--
				}
				mtime, err = time.ParseInLocation("Jan _2 15:04 2006", m[6]+" "+m[7]+" "+strconv.Itoa(year), loc)
			}
		} else {
			mtime, err = time.ParseInLocation("Jan _2 2006", m[6]+" "+m[7], loc)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v: %q", errListLine, err, line)
		}
		return &listing{name: filepath.Base(name), dir: m[1] == "d", size: int64(size), mtime: mtime}, nil
	}
	if m := dosLine.FindStringSubmatch(line); m != nil {
		layout := "01-02-06 3:04PM"
		if len(m[1]) == 10 {
			layout = "01-02-2006 3:04PM"
		}
		mtime, err := time.ParseInLocation(layout, m[1]+" "+m[2], loc)
		if err != nil {
			return nil, fmt.Errorf("%w: %v: %q", errListLine, err, line)
		}
		entry := &listing{name: m[5], dir: m[3] != "", mtime: mtime}
		if !entry.dir {
			size, err := strconv.ParseUint(m[4], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%w: %v: %q", errListLine, err, line)
			}
			entry.size = int64(size)
		}
		return entry, nil
	}
	return nil, fmt.Errorf("%w: %q", errListLine, line)
}
