// dropbox/cmd/dropbox/main.go - Dropbox driver C library exports
//
// Builds as: go build -buildmode=c-archive -o libdropbox.a ./dropbox/cmd/dropbox
// Exports: dropbox_version, dropbox_mount, dropbox_mount_secrets, dropbox_unmount, dropbox_stat,
// dropbox_listdir, dropbox_openfile, dropbox_writefile, dropbox_mkdir,
// dropbox_remove, dropbox_rename, dropbox_free.
//
// NOTE: cgo marshaling helpers (StringFromC, JSONToC, SetOutString, …)
// are intentionally inlined here rather than imported from
// github.com/antimatter-studios/go-networkfs/pkg/api/cgo. When cgo helpers
// are defined in a separate package, their `C.char` becomes a named
// type scoped to that package — not assignable to `*C.char` in any
// other package's main. The only portable way to share cgo glue is
// to copy it per-binary; that's what we do here.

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
	"io"
	"math"
	"unsafe"

	"github.com/antimatter-studios/go-networkfs/dropbox"
	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

var driver api.Driver = &dropbox.DropboxDriver{}

// --- local cgo marshaling helpers (see NOTE above) -------------------------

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

func setOutString(out **C.char, s string) {
	*out = C.CString(s)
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

//export dropbox_version
func dropbox_version() *C.char {
	return stringToC("1.0.0")
}

// mountID: unique identifier for this mount instance
// configJSON: {"access_token":"..."}
// Returns: 0 on success, error code on failure
//
//export dropbox_mount
func dropbox_mount(mountID C.int, configJSON *C.char) C.int {
	config := make(map[string]string)
	if err := jsonFromC(configJSON, &config); err != nil {
		return -1 // Invalid JSON
	}
	if err := mountConfig(int(mountID), config); err != nil {
		return 1
	}
	return 0
}

// mountConfig replaces the driver's connection with one for config.
func mountConfig(mountID int, config map[string]string) error {
	connecting.Lock()
	defer connecting.Unlock()
	if err := api.CheckConfig(driver, config); err != nil {
		return err // Refused, and the live mount goes on
	}
	// A mount replaces the driver's connection, so open transfers end first.
	mounts.DetachAll()
	if err := driver.Mount(context.Background(), config); err != nil {
		return err
	}
	mounts.Attach(mountID, driver)
	return nil
}

//export dropbox_unmount
func dropbox_unmount(mountID C.int) C.int {
	connecting.Lock()
	defer connecting.Unlock()
	mounts.DetachAll()
	if err := driver.Unmount(context.Background()); err != nil {
		return 1
	}
	return 0
}

// Returns JSON FileInfo or error (caller must free with dropbox_free)
//
//export dropbox_stat
func dropbox_stat(mountID C.int, path *C.char, outJSON **C.char) C.int {
	info, err := driver.Stat(context.Background(), stringFromC(path))
	if err != nil {
		setOutString(outJSON, C.GoString(errorToC(err)))
		return 1
	}
	*outJSON = jsonToC(info)
	return 0
}

// Returns JSON array of FileInfo (caller must free with dropbox_free)
//
//export dropbox_listdir
func dropbox_listdir(mountID C.int, path *C.char, outJSON **C.char) C.int {
	entries, err := driver.ListDir(context.Background(), stringFromC(path))
	if err != nil {
		setOutString(outJSON, C.GoString(errorToC(err)))
		return 1
	}
	*outJSON = jsonToC(entries)
	return 0
}

// Returns file data in out buffer (caller must free out.data with dropbox_free).
// On failure, and for an empty file, out.data is NULL and out.len is 0: there
// is nothing to free. The whole file is read before 0 is returned; a download
// that ends early returns 1, never a successful prefix.
//
//export dropbox_openfile
func dropbox_openfile(mountID C.int, path *C.char, out *C.ByteSlice) C.int {
	if out == nil {
		return 1
	}
	out.data = nil
	out.len = 0
	reader, err := driver.OpenFile(context.Background(), stringFromC(path))
	if err != nil {
		return 1
	}
	// Only io.EOF ends a read cleanly; io.ReadAll does not report it. Any
	// other error, io.ErrUnexpectedEOF from a body cut short of its
	// Content-Length included, fails the call.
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
// Returns: 0 once the driver has accepted the whole file, closing it included.
//
//export dropbox_writefile
func dropbox_writefile(mountID C.int, path *C.char, data C.ByteSlice) C.int {
	goData, ok := bytesFromC(data)
	if !ok {
		return 1
	}
	if err := api.WriteFile(driver, stringFromC(path), goData); err != nil {
		return 1
	}
	return 0
}

//export dropbox_mkdir
func dropbox_mkdir(mountID C.int, path *C.char) C.int {
	if err := driver.Mkdir(context.Background(), stringFromC(path)); err != nil {
		return 1
	}
	return 0
}

//export dropbox_remove
func dropbox_remove(mountID C.int, path *C.char) C.int {
	if err := driver.Remove(context.Background(), stringFromC(path)); err != nil {
		return 1
	}
	return 0
}

//export dropbox_rename
func dropbox_rename(mountID C.int, oldPath *C.char, newPath *C.char) C.int {
	if err := driver.Rename(context.Background(), stringFromC(oldPath), stringFromC(newPath)); err != nil {
		return 1
	}
	return 0
}

// Returns the server-computed checksum of path for algorithm via outHash
// (caller must free with dropbox_free). On failure *outHash is NULL. On
// non-zero return *outErr carries a message to free with dropbox_free:
//
//	0  success
//	1  failure: unmounted ID or a transport/server error
//	2  the driver does not support checksums
//	3  the driver cannot compute the algorithm; nothing was downloaded
//
//export dropbox_checksum
func dropbox_checksum(mountID C.int, path *C.char, algorithm *C.char, outHash **C.char, outErr **C.char) C.int {
	if outHash != nil {
		*outHash = nil
	}
	if outErr != nil {
		*outErr = nil
	}
	sum, err := api.Checksum(context.Background(), driver, stringFromC(path), stringFromC(algorithm))
	if err != nil {
		setOutString(outErr, err.Error())
		if errors.Is(err, api.ErrNotSupported) {
			return 2
		}
		if errors.Is(err, api.ErrUnsupportedAlgorithm) {
			return 3
		}
		return 1
	}
	setOutString(outHash, sum)
	return 0
}

// Frees memory allocated by dropbox_stat, dropbox_listdir, dropbox_openfile,
// dropbox_writefile, dropbox_checksum, dropbox_version. Safe to call with NULL.
//
//export dropbox_free
func dropbox_free(ptr *C.char) {
	if ptr != nil {
		C.free(unsafe.Pointer(ptr))
	}
}

func main() {}
