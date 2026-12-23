// cmd/networkfs/main.go - Unified C library exports for all drivers
//
// Builds as: go build -buildmode=c-archive -o libnetworkfs.a ./cmd/networkfs
// Exports: networkfs_version, networkfs_mount, networkfs_unmount,
// networkfs_stat, networkfs_listdir, networkfs_openfile, networkfs_writefile,
// networkfs_mkdir, networkfs_remove, networkfs_rename, networkfs_writefile_if,
// networkfs_writefile_if_revision, networkfs_remove_if, networkfs_rename_if,
// networkfs_same_revision, networkfs_readlink, networkfs_symlink,
// networkfs_statfs, networkfs_checksum, networkfs_rename_over,
// networkfs_get_thumbnail, networkfs_free.
//
// Unlike the per-driver libraries (libftp.a, libsftp.a, etc.), this archive
// links every registered driver and dispatches by driver_type at mount time.
// Callers pick the backend by passing driver_type to networkfs_mount:
//   1=FTP, 2=SFTP, 3=SMB, 4=Dropbox, 5=WebDAV, 6=GDrive, 7=S3.
//
// NOTE: cgo marshaling helpers are inlined here for the same reason as the
// per-driver mains — see ftp/cmd/ftp/main.go for the explanation.

package main

/*
#include <stdlib.h>
#include <string.h>
#include <stdint.h>

typedef struct {
	char* data;
	size_t len;
} ByteSlice;
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"sync"
	"time"
	"unsafe"

	"github.com/antimatter-studios/go-networkfs/pkg/api"

	// Blank imports: each driver's init() registers itself with api.registry.
	_ "github.com/antimatter-studios/go-networkfs/dropbox"
	_ "github.com/antimatter-studios/go-networkfs/ftp"
	_ "github.com/antimatter-studios/go-networkfs/gdrive"
	_ "github.com/antimatter-studios/go-networkfs/onedrive"
	_ "github.com/antimatter-studios/go-networkfs/s3"
	_ "github.com/antimatter-studios/go-networkfs/sftp"
	_ "github.com/antimatter-studios/go-networkfs/smb"
	_ "github.com/antimatter-studios/go-networkfs/webdav"
)

var manager = api.NewMountManager()

var (
	deadlineMu        sync.RWMutex
	mountDeadlines    = map[int]int{}
	defaultDeadlineMs int64
)

func callContext(mountID int) (context.Context, context.CancelFunc) {
	deadlineMu.RLock()
	ms := mountDeadlines[mountID]
	if ms == 0 {
		ms = int(defaultDeadlineMs)
	}
	deadlineMu.RUnlock()
	if ms == 0 {
		if v := os.Getenv("NETWORKFS_CALL_TIMEOUT_MS"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				ms = n
			}
		}
	}
	if ms > 0 {
		return context.WithTimeout(context.Background(), time.Duration(ms)*time.Millisecond)
	}
	return context.Background(), func() {}
}

//export networkfs_set_deadline_ms
func networkfs_set_deadline_ms(ms C.int) {
	deadlineMu.Lock()
	defaultDeadlineMs = int64(ms)
	deadlineMu.Unlock()
}

func contextStatus(err error) C.int {
	if api.IsContextError(err) {
		return 4
	}
	return 1
}

// --- local cgo marshaling helpers ------------------------------------------

func stringFromC(cstr *C.char) string {
	if cstr == nil {
		return ""
	}
	return C.GoString(cstr)
}

func jsonFromC(cstr *C.char, v interface{}) error {
	return json.Unmarshal([]byte(stringFromC(cstr)), v)
}

func stringToC(s string) *C.char {
	return C.CString(s)
}

func jsonToC(v interface{}) *C.char {
	data, err := json.Marshal(v)
	if err != nil {
		errData, _ := json.Marshal(map[string]string{"error": err.Error()})
		return C.CString(string(errData))
	}
	return C.CString(string(data))
}

func errorToC(err error) *C.char {
	if err == nil {
		return nil
	}
	return C.CString(err.Error())
}

// setOutString hands s to the caller. A NULL out means the caller does not
// want it: nothing is allocated, and the export's return code still stands.
func setOutString(out **C.char, s string) {
	if out == nil {
		return
	}
	*out = C.CString(s)
}

// setOutJSON is setOutString for v as JSON.
func setOutJSON(out **C.char, v interface{}) {
	if out == nil {
		return
	}
	*out = jsonToC(v)
}

func setOutBytes(outData **C.char, outLen *C.size_t, data []byte) {
	if len(data) == 0 {
		*outData = nil
		*outLen = 0
		return
	}
	*outData = (*C.char)(C.CBytes(data))
	*outLen = C.size_t(len(data))
}

// maxWriteLen is the longest buffer a write accepts: C.GoBytes takes its
// length as a C int, and a write is buffered in memory whole.
const maxWriteLen = math.MaxInt32

// bytesFromC copies a caller's buffer into Go memory, after checking that its
// length can be represented and that a nonzero length comes with a pointer.
// It reads nothing when either check fails. A zero length is a valid, empty
// buffer whatever the pointer holds.
func bytesFromC(data C.ByteSlice) ([]byte, bool) {
	if data.len == 0 {
		return []byte{}, true
	}
	if data.data == nil || uint64(data.len) > maxWriteLen {
		return nil, false
	}
	return C.GoBytes(unsafe.Pointer(data.data), C.int(data.len)), true
}

// --- exports ---------------------------------------------------------------

//export networkfs_version
func networkfs_version() *C.char {
	return stringToC("1.0.0")
}

// mountID: unique identifier for this mount instance
// driverType: 1=FTP, 2=SFTP, 3=SMB, 4=Dropbox, 5=WebDAV, 6=GDrive, 7=S3
// configJSON: driver-specific config, e.g. {"host":"...","user":"...",...}
// outErr: on non-zero return, receives a human-readable, classified error
// message (e.g. "cannot resolve host", "authentication failed", "remote path
// does not exist"). Caller must free with networkfs_free. On success, *outErr
// is left untouched; callers should initialise it to NULL.
// Returns: 0 on success, 1 on unknown driver type, 2 on mount failure, -1 on invalid JSON
//
//export networkfs_mount
func networkfs_mount(mountID C.int, driverType C.int, configJSON *C.char, outErr **C.char) C.int {
	config := make(map[string]string)
	if err := jsonFromC(configJSON, &config); err != nil {
		setOutString(outErr, "invalid config JSON: "+err.Error())
		return -1
	}
	if v := config["deadline_ms"]; v != "" {
		if ms, err := strconv.Atoi(v); err == nil && ms >= 0 {
			deadlineMu.Lock()
			mountDeadlines[int(mountID)] = ms
			deadlineMu.Unlock()
		}
	}
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	if err := manager.Mount(ctx, int(mountID), int(driverType), config); err != nil {
		if err == api.ErrUnknownDriverType {
			setOutString(outErr, fmt.Sprintf("unknown driver type: %d", int(driverType)))
			return 1
		}
		setOutString(outErr, err.Error())
		return 2
	}
	return 0
}

//export networkfs_unmount
func networkfs_unmount(mountID C.int) C.int {
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	if err := manager.Unmount(ctx, int(mountID)); err != nil {
		return contextStatus(err)
	}
	deadlineMu.Lock()
	delete(mountDeadlines, int(mountID))
	deadlineMu.Unlock()
	return 0
}

// Returns JSON FileInfo (caller must free with networkfs_free). On failure
// *outJSON is NULL, except for an unknown mount where it carries "mount not
// found". FileInfo includes "revision", the server's opaque revision, when the
// driver reports one; pass it back unchanged to the *_if exports.
//
//export networkfs_stat
func networkfs_stat(mountID C.int, path *C.char, outJSON **C.char) C.int {
	if outJSON != nil {
		*outJSON = nil
	}
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		setOutString(outJSON, "mount not found")
		return 1
	}
	defer release()
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	info, err := driver.Stat(ctx, stringFromC(path))
	if err != nil {
		return contextStatus(err)
	}
	setOutJSON(outJSON, info)
	return 0
}

// Returns JSON array of FileInfo (caller must free with networkfs_free)
//
//export networkfs_listdir
func networkfs_listdir(mountID C.int, path *C.char, outJSON **C.char) C.int {
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		setOutString(outJSON, "mount not found")
		return 1
	}
	defer release()
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	entries, err := driver.ListDir(ctx, stringFromC(path))
	if err != nil {
		setOutString(outJSON, err.Error())
		return contextStatus(err)
	}
	// Empty directories: drivers that return a nil slice (OneDrive,
	// possibly others) would otherwise marshal to JSON `null`, which
	// the Swift caller's `[RemoteFileInfo]` decoder rejects with
	// "Expected Array but found null". Normalise nil → [] so the C
	// ABI contract ("JSON array of FileInfo") holds for every driver.
	if entries == nil {
		entries = []api.FileInfo{}
	}
	setOutJSON(outJSON, entries)
	return 0
}

// Returns file data in out buffer (caller must free out.data with networkfs_free).
// On failure, and for an empty file, out.data is NULL and out.len is 0: there
// is nothing to free. The whole file is read before 0 is returned; a download
// that ends early returns 1, never a successful prefix.
//
//export networkfs_openfile
func networkfs_openfile(mountID C.int, path *C.char, out *C.ByteSlice) C.int {
	if out == nil {
		return 1
	}
	out.data = nil
	out.len = 0
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		return 1
	}
	defer release()
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	reader, err := driver.OpenFile(ctx, stringFromC(path))
	if err != nil {
		return contextStatus(err)
	}
	// Only io.EOF ends a read cleanly; io.ReadAll does not report it. Any
	// other error, io.ErrUnexpectedEOF from a body cut short of its
	// Content-Length included, fails the call rather than handing back a
	// prefix of the file as if it were all of it.
	data, readErr := io.ReadAll(reader)
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil {
		return 1
	}

	setOutBytes(&out.data, &out.len, data)
	return 0
}

// data: file contents to write. data.len is at most 2^31 - 1, and a nonzero
// data.len needs a non-NULL data.data; a buffer that breaks either rule is
// refused before it is read, and nothing is sent. A zero data.len writes an
// empty file whatever data.data holds.
// Returns: 0 on success
//
//export networkfs_writefile
func networkfs_writefile(mountID C.int, path *C.char, data C.ByteSlice) C.int {
	goData, ok := bytesFromC(data)
	if !ok {
		return 1
	}
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		return 1
	}
	defer release()
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	if err := api.WriteFileContext(ctx, driver, stringFromC(path), goData); err != nil {
		return 1
	}
	return 0
}

//export networkfs_mkdir
func networkfs_mkdir(mountID C.int, path *C.char) C.int {
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		return 1
	}
	defer release()
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	if err := driver.Mkdir(ctx, stringFromC(path)); err != nil {
		return contextStatus(err)
	}
	return 0
}

//export networkfs_remove
func networkfs_remove(mountID C.int, path *C.char) C.int {
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		return 1
	}
	defer release()
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	if err := driver.Remove(ctx, stringFromC(path)); err != nil {
		return contextStatus(err)
	}
	return 0
}

//export networkfs_rename
func networkfs_rename(mountID C.int, oldPath *C.char, newPath *C.char) C.int {
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		return 1
	}
	defer release()
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	if err := driver.Rename(ctx, stringFromC(oldPath), stringFromC(newPath)); err != nil {
		return contextStatus(err)
	}
	return 0
}

// --- conditional mutations -------------------------------------------------
//
// A revision is the opaque "revision" string from networkfs_stat or
// networkfs_listdir, passed back exactly as it was received, and compared
// with networkfs_same_revision, never with strcmp. The caller owns
// every string it passes; nothing is retained after the call returns. A NULL
// revision is the same as an empty one.
//
// The server enforces the condition while it applies the change; nothing is
// checked beforehand. Every conditional export returns:
//
//	0  success
//	1  failure: bad arguments, unmounted ID, or a transport/server error
//	2  precondition conflict: the remote file was not at the given revision
//	   (another client changed, replaced, created or removed it), and nothing
//	   at the named paths was changed
//	3  the driver cannot have the condition enforced by its server; nothing
//	   was sent, and the operation is never performed unconditionally instead
const (
	conditionalOK          = 0
	conditionalFailed      = 1
	conditionalConflict    = 2
	conditionalUnsupported = 3
)

func conditionalStatus(err error) C.int {
	switch {
	case err == nil:
		return conditionalOK
	case errors.Is(err, api.ErrPreconditionFailed):
		return conditionalConflict
	case errors.Is(err, api.ErrConditionNotSupported):
		return conditionalUnsupported
	}
	return conditionalFailed
}

// Writes data to path only if the file there is at revision. An empty or NULL
// revision writes only if nothing exists at path, so an existing file is never
// replaced. data follows networkfs_writefile's rules. A refused or failed write
// leaves the existing file and its directory as they were.
//
//export networkfs_writefile_if
func networkfs_writefile_if(mountID C.int, path *C.char, data C.ByteSlice, revision *C.char) C.int {
	goData, ok := bytesFromC(data)
	if !ok {
		return conditionalFailed
	}
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		return conditionalFailed
	}
	defer release()
	return conditionalStatus(api.WriteFileIfMatch(driver, stringFromC(path), stringFromC(revision), goData))
}

// Writes exactly as networkfs_writefile_if does, and on success sets *newRevision
// to the revision of the state the write created: the revision to pass to the
// next conditional write, obtained without a stat that could report another
// client's later save instead. The string is allocated here and the caller
// frees it with networkfs_free.
//
// *newRevision is NULL on every non-zero return, and also on a successful
// write whose revision the driver could not establish. That NULL means the
// write went through but what is on the server now is unknown: treat the file
// as after a conflict -- read it again and reconcile -- and do not stat it for
// a revision to carry forward. newRevision may itself be NULL, and the call
// is then networkfs_writefile_if.
//
//export networkfs_writefile_if_revision
func networkfs_writefile_if_revision(mountID C.int, path *C.char, data C.ByteSlice, revision *C.char, newRevision **C.char) C.int {
	if newRevision != nil {
		*newRevision = nil
	}
	goData, ok := bytesFromC(data)
	if !ok {
		return conditionalFailed
	}
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		return conditionalFailed
	}
	defer release()
	created, err := api.WriteFileIfMatchRevision(driver, stringFromC(path), stringFromC(revision), goData)
	if err == nil && created != "" && newRevision != nil {
		*newRevision = C.CString(created)
	}
	return conditionalStatus(err)
}

// Removes path (a directory with its contents) only if it is at revision,
// which may not be empty or NULL.
//
//export networkfs_remove_if
func networkfs_remove_if(mountID C.int, path *C.char, revision *C.char) C.int {
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		return conditionalFailed
	}
	defer release()
	return conditionalStatus(api.RemoveIfMatch(driver, stringFromC(path), stringFromC(revision)))
}

// Moves oldPath to newPath only if oldPath is at oldRevision, which may not be
// empty or NULL. An empty or NULL newRevision requires that nothing exist at
// newPath; otherwise newPath must be at newRevision and is replaced.
//
//export networkfs_rename_if
func networkfs_rename_if(mountID C.int, oldPath *C.char, newPath *C.char, oldRevision *C.char, newRevision *C.char) C.int {
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		return conditionalFailed
	}
	defer release()
	return conditionalStatus(api.RenameIfMatch(driver, stringFromC(oldPath), stringFromC(newPath),
		stringFromC(oldRevision), stringFromC(newRevision)))
}

// Returns 1 if revisions a and b, as networkfs_stat and networkfs_listdir report
// them, name the same state of a file, and 0 otherwise. Compare revisions
// with it, never with strcmp: a server can report one state as two
// different strings (a WebDAV entity tag marked weak, W/"x", and later the
// same tag strong, "x"). An empty or NULL revision names no state, so it is
// never the same as anything.
//
//export networkfs_same_revision
func networkfs_same_revision(a *C.char, b *C.char) C.int {
	if api.SameRevision(stringFromC(a), stringFromC(b)) {
		return 1
	}
	return 0
}

// Returns the target stored in the symbolic link at path via outTarget
// (caller must free with networkfs_free). On failure, *outTarget is NULL.
// On non-zero return, *outErr carries a message to free with
// networkfs_free:
//
//	0  success
//	1  failure: bad arguments, unmounted ID, or a transport/server error
//	2  the driver does not support reading symbolic links; nothing was sent
//	4  the context deadline expired
//
//export networkfs_readlink
func networkfs_readlink(mountID C.int, path *C.char, outTarget **C.char, outErr **C.char) C.int {
	if outTarget != nil {
		*outTarget = nil
	}
	if outErr != nil {
		*outErr = nil
	}
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		setOutString(outErr, "mount not found")
		return 1
	}
	defer release()
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	target, err := api.Readlink(ctx, driver, stringFromC(path))
	if err != nil {
		setOutString(outErr, err.Error())
		if errors.Is(err, api.ErrNotSupported) {
			return 2
		}
		return contextStatus(err)
	}
	setOutString(outTarget, target)
	return 0
}

// Creates a symbolic link at linkPath whose stored target is target. target
// is stored verbatim, so a relative target is resolved by the server from
// linkPath's directory. On non-zero return, *outErr carries a message to
// free with networkfs_free. Return codes are networkfs_readlink's.
//
//export networkfs_symlink
func networkfs_symlink(mountID C.int, target *C.char, linkPath *C.char, outErr **C.char) C.int {
	if outErr != nil {
		*outErr = nil
	}
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		setOutString(outErr, "mount not found")
		return 1
	}
	defer release()
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	if err := api.Symlink(ctx, driver, stringFromC(target), stringFromC(linkPath)); err != nil {
		setOutString(outErr, err.Error())
		if errors.Is(err, api.ErrNotSupported) {
			return 2
		}
		return contextStatus(err)
	}
	return 0
}

// Returns JSON of api.FSInfo for the filesystem holding path (caller must
// free with networkfs_free). On non-zero return, *outJSON carries a
// message to free with networkfs_free:
//
//	0  success
//	1  failure: bad arguments, unmounted ID, or a transport/server error
//	2  the driver does not support free-space queries; nothing was sent
//	4  the context deadline expired
//
//export networkfs_statfs
func networkfs_statfs(mountID C.int, path *C.char, outJSON **C.char) C.int {
	if outJSON != nil {
		*outJSON = nil
	}
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		setOutString(outJSON, "mount not found")
		return 1
	}
	defer release()
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	info, err := api.StatFS(ctx, driver, stringFromC(path))
	if err != nil {
		setOutString(outJSON, err.Error())
		if errors.Is(err, api.ErrNotSupported) {
			return 2
		}
		return contextStatus(err)
	}
	setOutJSON(outJSON, info)
	return 0
}

// Returns the server-computed checksum of path for algorithm via
// outHash (caller must free with networkfs_free). On failure, *outHash is
// NULL. On non-zero return, *outErr carries a message to free with
// networkfs_free:
//
//	0  success
//	1  failure: bad arguments, unmounted ID, or a transport/server error
//	2  the driver does not support checksums; nothing was downloaded
//	3  the driver cannot compute the algorithm; nothing was downloaded
//	4  the context deadline expired
//
//export networkfs_checksum
func networkfs_checksum(mountID C.int, path *C.char, algorithm *C.char, outHash **C.char, outErr **C.char) C.int {
	if outHash != nil {
		*outHash = nil
	}
	if outErr != nil {
		*outErr = nil
	}
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		setOutString(outErr, "mount not found")
		return 1
	}
	defer release()
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	sum, err := api.Checksum(ctx, driver, stringFromC(path), stringFromC(algorithm))
	if err != nil {
		setOutString(outErr, err.Error())
		if errors.Is(err, api.ErrNotSupported) {
			return 2
		}
		if errors.Is(err, api.ErrUnsupportedAlgorithm) {
			return 3
		}
		return contextStatus(err)
	}
	setOutString(outHash, sum)
	return 0
}

// Moves oldPath to newPath, replacing an existing target atomically. Drivers
// that cannot guarantee atomic replacement return 2 and change nothing; the
// operation is never emulated with remove-then-rename. On non-zero return,
// *outErr carries a message to free with networkfs_free:
//
//	0  success
//	1  failure: bad arguments, unmounted ID, or a transport/server error
//	2  the driver does not support atomic rename-over; nothing was changed
//	4  the context deadline expired
//
//export networkfs_rename_over
func networkfs_rename_over(mountID C.int, oldPath *C.char, newPath *C.char, outErr **C.char) C.int {
	if outErr != nil {
		*outErr = nil
	}
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		setOutString(outErr, "mount not found")
		return 1
	}
	defer release()
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	if err := api.RenameOver(ctx, driver, stringFromC(oldPath), stringFromC(newPath)); err != nil {
		setOutString(outErr, err.Error())
		if errors.Is(err, api.ErrNotSupported) {
			return 2
		}
		return contextStatus(err)
	}
	return 0
}

// Returns thumbnail bytes via out (caller must free out.data with
// networkfs_free). On non-zero return, out.data is NULL, out.len is 0 and
// *outErr carries a human-readable message (caller frees with
// networkfs_free). A NULL out returns 1 before any work is done.
//
//export networkfs_get_thumbnail
func networkfs_get_thumbnail(mountID C.int, path *C.char, sizePx C.int,
	out *C.ByteSlice, outErr **C.char) C.int {
	if out == nil {
		setOutString(outErr, "out is NULL")
		return 1
	}
	out.data = nil
	out.len = 0
	driver, release, ok := manager.Acquire(int(mountID))
	if !ok {
		setOutString(outErr, "mount not found")
		return 1
	}
	defer release()
	ctx, cancel := callContext(int(mountID))
	defer cancel()
	t, ok := driver.(api.Thumbnailer)
	if !ok {
		setOutString(outErr, "driver does not support thumbnails")
		return 2
	}
	data, err := t.GetThumbnail(ctx, stringFromC(path), int(sizePx))
	if err != nil {
		setOutString(outErr, err.Error())
		return 3
	}
	setOutBytes(&out.data, &out.len, data)
	return 0
}

// Returns JSON array of registered driver type IDs (caller must free with networkfs_free)
//
//export networkfs_drivers
func networkfs_drivers(outJSON **C.char) C.int {
	setOutJSON(outJSON, api.ListDriverTypes())
	return 0
}

// Returns a JSON object with this mount's transport byte/op counters
// (caller must free `outJSON` with networkfs_free):
//
//	{
//	  "bytes_read":    <uint64>,  // response body bytes received
//	  "bytes_written": <uint64>,  // request body bytes sent
//	  "ops_read":      <uint64>,  // completed responses
//	  "ops_written":   <uint64>   // issued requests
//	}
//
// Returns all-zero counters when:
//   - the mount doesn't exist (still returns 0, *not* an error, so the
//     1 Hz Swift poller doesn't spam errors during teardown), or
//   - the driver is non-HTTP (FTP/SFTP/SMB) and so doesn't implement
//     api.StatsProvider.
//
//export networkfs_get_stats
func networkfs_get_stats(mountID C.int32_t, outJSON **C.char) C.int {
	stats := manager.Stats(int(mountID))
	if stats == nil {
		setOutJSON(outJSON, map[string]uint64{
			"bytes_read":    0,
			"bytes_written": 0,
			"ops_read":      0,
			"ops_written":   0,
		})
		return 0
	}
	br, bw, or, ow := stats.Snapshot()
	setOutJSON(outJSON, map[string]uint64{
		"bytes_read":    br,
		"bytes_written": bw,
		"ops_read":      or,
		"ops_written":   ow,
	})
	return 0
}

// Frees memory allocated by the exports above. Safe to call with NULL.
//
//export networkfs_free
func networkfs_free(ptr *C.char) {
	if ptr != nil {
		C.free(unsafe.Pointer(ptr))
	}
}

func main() {}
