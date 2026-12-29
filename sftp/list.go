// sftp/list.go - Listing a directory a page at a time.
//
// pkg/sftp reads a directory whole: its ReadDir sends SSH_FXP_READDIR until
// the server says the directory has ended, and only then returns. So a
// listing is read here over an SFTP channel of its own on the mount's SSH
// connection, one READDIR answer at a time (api.DirStreamer). The channel
// carries nothing but OPENDIR, READDIR and CLOSE, and one request is in
// flight on it at a time, so listings in progress together, nested ones
// included, take turns on it between pages.

package sftp

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/antimatter-studios/go-networkfs/internal/observe"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

var _ api.DirStreamer = (*SFTPDriver)(nil)

// SFTP version 3 packet types and status codes (draft-ietf-secsh-filexfer-02).
const (
	fxpInit    = 1
	fxpVersion = 2
	fxpOpendir = 11
	fxpReaddir = 12
	fxpClose   = 4
	fxpStatus  = 101
	fxpHandle  = 102
	fxpName    = 104

	fxOK               = 0
	fxEOF              = 1
	fxNoSuchFile       = 2
	fxPermissionDenied = 3

	attrSize        = 0x00000001
	attrUIDGID      = 0x00000002
	attrPermissions = 0x00000004
	attrACModTime   = 0x00000008
	attrExtended    = 0x80000000
)

// maxPacket is the largest answer the listing channel accepts. A READDIR
// answer is one page of names, which servers keep well under this.
const maxPacket = 1 << 22

// errMalformed is an answer the listing channel cannot read.
var errMalformed = errors.New("sftp: malformed packet")

// dirReader is an SFTP channel used only for listing directories.
type dirReader struct {
	mu     sync.Mutex
	ch     ssh.Channel
	in     *bufio.Reader
	lastID uint32
	// failed is set once the channel can no longer be used.
	failed error
}

// openDirReader opens an SFTP channel on conn for listings.
func openDirReader(conn *ssh.Client) (*dirReader, error) {
	ch, requests, err := conn.OpenChannel("session", nil)
	if err != nil {
		return nil, err
	}
	go ssh.DiscardRequests(requests)
	ok, err := ch.SendRequest("subsystem", true, ssh.Marshal(struct{ Name string }{"sftp"}))
	if err == nil && !ok {
		err = errors.New("sftp: the server refused the sftp subsystem")
	}
	if err != nil {
		_ = ch.Close()
		return nil, err
	}
	r := &dirReader{ch: ch, in: bufio.NewReader(ch)}
	init := []byte{0, 0, 0, 5, fxpInit, 0, 0, 0, 3}
	if _, err := ch.Write(init); err != nil {
		_ = ch.Close()
		return nil, err
	}
	typ, _, err := r.readPacket()
	if err == nil && typ != fxpVersion {
		err = fmt.Errorf("sftp: answer %d to init", typ)
	}
	if err != nil {
		_ = ch.Close()
		return nil, err
	}
	return r, nil
}

func (r *dirReader) close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed == nil {
		r.failed = errReaderClosed
	}
	return r.ch.Close()
}

// errReaderClosed reads as a connection error to isConnError, so a listing
// begun on a closed reader is retried on a new one.
var errReaderClosed = errors.New("sftp: listing channel: use of closed network connection")

func (r *dirReader) readPacket() (byte, []byte, error) {
	var head [5]byte
	if _, err := io.ReadFull(r.in, head[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(head[:4])
	if n < 1 || n > maxPacket {
		return 0, nil, fmt.Errorf("sftp: packet of %d bytes", n)
	}
	body := make([]byte, n-1)
	if _, err := io.ReadFull(r.in, body); err != nil {
		return 0, nil, err
	}
	return head[4], body, nil
}

// call sends one request carrying args after its id and returns the answer
// to it, without the id. A failure to send or read ends the channel.
func (r *dirReader) call(typ byte, args []byte) (byte, []byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed != nil {
		return 0, nil, r.failed
	}
	r.lastID++
	id := r.lastID
	packet := make([]byte, 9, 9+len(args))
	binary.BigEndian.PutUint32(packet, uint32(5+len(args)))
	packet[4] = typ
	binary.BigEndian.PutUint32(packet[5:], id)
	packet = append(packet, args...)
	answer, data, err := r.exchange(packet)
	if err == nil {
		var got uint32
		if got, data, err = takeUint32(data); err == nil && got != id {
			err = fmt.Errorf("sftp: answer to request %d, expected %d", got, id)
		}
	}
	if err != nil {
		r.failed = err
		_ = r.ch.Close()
		return 0, nil, err
	}
	return answer, data, nil
}

func (r *dirReader) exchange(packet []byte) (byte, []byte, error) {
	if _, err := r.ch.Write(packet); err != nil {
		return 0, nil, err
	}
	return r.readPacket()
}

func (r *dirReader) opendir(p string) (string, error) {
	typ, data, err := r.call(fxpOpendir, appendString(nil, p))
	if err != nil {
		return "", err
	}
	switch typ {
	case fxpHandle:
		handle, _, err := takeString(data)
		return handle, err
	case fxpStatus:
		return "", statusError(data)
	}
	return "", fmt.Errorf("sftp: answer %d to opendir", typ)
}

func (r *dirReader) closeHandle(handle string) error {
	typ, data, err := r.call(fxpClose, appendString(nil, handle))
	if err != nil {
		return err
	}
	if typ != fxpStatus {
		return fmt.Errorf("sftp: answer %d to close", typ)
	}
	if err := statusError(data); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// readdir returns the next page of the directory, or io.EOF at its end.
func (r *dirReader) readdir(handle string) ([]os.FileInfo, error) {
	typ, data, err := r.call(fxpReaddir, appendString(nil, handle))
	if err != nil {
		return nil, err
	}
	switch typ {
	case fxpStatus:
		if err := statusError(data); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("sftp: readdir answered OK without names")
	case fxpName:
	default:
		return nil, fmt.Errorf("sftp: answer %d to readdir", typ)
	}
	count, data, err := takeUint32(data)
	if err != nil {
		return nil, err
	}
	// Each name takes at least 12 bytes, which bounds count by what arrived.
	if uint64(count)*12 > uint64(len(data)) {
		return nil, errMalformed
	}
	page := make([]os.FileInfo, 0, count)
	for range count {
		var name string
		var stat *sftp.FileStat
		if name, data, err = takeString(data); err != nil {
			return nil, err
		}
		if _, data, err = takeString(data); err != nil { // the ls-style long name
			return nil, err
		}
		if stat, data, err = takeAttrs(data); err != nil {
			return nil, err
		}
		page = append(page, fileInfo{name: path.Base(name), stat: stat})
	}
	return page, nil
}

// statusError is what an SSH_FXP_STATUS answer reports: nil for OK, io.EOF,
// os.ErrNotExist and os.ErrPermission as pkg/sftp reports them, and the
// server's message otherwise.
func statusError(data []byte) error {
	code, rest, err := takeUint32(data)
	if err != nil {
		return err
	}
	switch code {
	case fxOK:
		return nil
	case fxEOF:
		return io.EOF
	case fxNoSuchFile:
		return os.ErrNotExist
	case fxPermissionDenied:
		return os.ErrPermission
	}
	msg, _, _ := takeString(rest)
	return fmt.Errorf("sftp: %q (SSH_FX_%d)", msg, code)
}

func appendString(b []byte, s string) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(s)))
	return append(b, s...)
}

func takeUint32(b []byte) (uint32, []byte, error) {
	if len(b) < 4 {
		return 0, nil, errMalformed
	}
	return binary.BigEndian.Uint32(b), b[4:], nil
}

func takeString(b []byte) (string, []byte, error) {
	n, b, err := takeUint32(b)
	if err != nil {
		return "", nil, err
	}
	if uint64(n) > uint64(len(b)) {
		return "", nil, errMalformed
	}
	return string(b[:n]), b[n:], nil
}

func takeAttrs(b []byte) (*sftp.FileStat, []byte, error) {
	flags, b, err := takeUint32(b)
	if err != nil {
		return nil, nil, err
	}
	var stat sftp.FileStat
	if flags&attrSize != 0 {
		if len(b) < 8 {
			return nil, nil, errMalformed
		}
		stat.Size, b = binary.BigEndian.Uint64(b), b[8:]
	}
	fields := []*uint32{}
	if flags&attrUIDGID != 0 {
		fields = append(fields, &stat.UID, &stat.GID)
	}
	if flags&attrPermissions != 0 {
		fields = append(fields, &stat.Mode)
	}
	if flags&attrACModTime != 0 {
		fields = append(fields, &stat.Atime, &stat.Mtime)
	}
	for _, field := range fields {
		if *field, b, err = takeUint32(b); err != nil {
			return nil, nil, err
		}
	}
	if flags&attrExtended != 0 {
		var count uint32
		if count, b, err = takeUint32(b); err != nil {
			return nil, nil, err
		}
		for range 2 * count {
			if _, b, err = takeString(b); err != nil {
				return nil, nil, err
			}
		}
	}
	return &stat, b, nil
}

// fileInfo describes a listed entry as pkg/sftp's own does.
type fileInfo struct {
	name string
	stat *sftp.FileStat
}

func (f fileInfo) Name() string       { return f.name }
func (f fileInfo) Size() int64        { return int64(f.stat.Size) }
func (f fileInfo) Mode() os.FileMode  { return f.stat.FileMode() }
func (f fileInfo) ModTime() time.Time { return time.Unix(int64(f.stat.Mtime), 0) }
func (f fileInfo) IsDir() bool        { return f.Mode().IsDir() }
func (f fileInfo) Sys() any           { return f.stat }

// dirReader returns the mount's listing channel, opening one on the current
// connection when there is none or the last one failed.
func (m *sftpMount) dirReader() (*dirReader, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lister != nil {
		m.lister.mu.Lock()
		failed := m.lister.failed
		m.lister.mu.Unlock()
		if failed == nil {
			return m.lister, nil
		}
		m.lister = nil
	}
	if m.sshConn == nil {
		// Another operation lost the connection since this one began.
		// withReconnect makes it again.
		return nil, errReaderClosed
	}
	r, err := openDirReader(m.sshConn)
	if err != nil {
		return nil, err
	}
	m.lister = r
	return r, nil
}

// ListDirFunc implements api.DirStreamer: the directory is read one READDIR
// answer at a time. A connection lost before the directory is open is made
// again; one lost later fails the listing, which cannot resume where it was.
func (d *SFTPDriver) ListDirFunc(ctx context.Context, dir string, yield func(api.FileInfo) error) error {
	return observe.List(&d.observed, dir, yield, func(yield func(api.FileInfo) error) error {
		return d.listDirFunc(ctx, dir, yield)
	})
}

func (d *SFTPDriver) listDirFunc(ctx context.Context, dir string, yield func(api.FileInfo) error) error {
	done, yield := d.log.Load().TimeListing(yield)
	defer done()
	m, release := d.mounts.Acquire()
	if m == nil {
		return api.ErrNotConnected
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return err
	}

	var r *dirReader
	var handle string
	err := m.withReconnect("list_dir", func(client *sftp.Client) error {
		reader, err := m.dirReader()
		if err != nil {
			return err
		}
		absDir, err := m.resolvePath(client, dir, true)
		if err != nil {
			return mapMissing(err, client.Stat, m.rootPath+dir)
		}
		h, err := reader.opendir(absDir)
		if err != nil {
			return mapMissing(notDirectory(err, absDir, dir, client.Stat), client.Stat, absDir)
		}
		r, handle = reader, h
		return nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = r.closeHandle(handle) }()

	prefix := dir
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := r.readdir(handle)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, f := range page {
			name := f.Name()
			if name == "." || name == ".." {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := yield(api.FileInfo{
				Name:    name,
				Path:    prefix + name,
				IsDir:   f.IsDir(),
				Size:    f.Size(),
				ModTime: f.ModTime().Unix(),
				Mode:    uint32(f.Mode()),
			}); err != nil {
				return err
			}
		}
	}
}
