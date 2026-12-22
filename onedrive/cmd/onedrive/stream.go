// onedrive/cmd/onedrive/stream.go - Streaming transfer and listing exports.
//
// The same exports are in every archive, copied per binary for the reason
// main.go gives: cgo types cannot be shared between packages.
// scripts/tests/stream-exports.sh holds the copies together.

package main

/*
#include <stddef.h>
#include <stdint.h>
*/
import "C"

import (
	"errors"
	"math"
	"sync"
	"unsafe"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// streams holds the one mount this archive's driver has, for its transfers:
// onedrive_mount attaches it and onedrive_unmount detaches it, ending them.
var (
	mounts  = api.NewMountManager()
	streams = api.NewHandles(mounts)
)

// connecting is held across a whole onedrive_mount or onedrive_unmount. The driver has
// one connection, so a mount overtaken by another would otherwise attach its
// ID to the other's connection.
var connecting sync.Mutex

// transferBuffer views a caller's buffer, after checking that its length can
// be represented and that a nonzero length comes with a pointer.
func transferBuffer(data *C.char, size C.size_t) ([]byte, error) {
	if size == 0 {
		return nil, nil
	}
	if data == nil || uint64(size) > math.MaxInt {
		return nil, errors.New("invalid buffer")
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(data)), int(size)), nil
}

// transferResult hands status to C, with err's message in *outErr when the
// caller asked for one.
func transferResult(outErr **C.char, status int, err error) C.int {
	if err != nil && outErr != nil {
		setOutString(outErr, err.Error())
	}
	return C.int(status)
}

// openResult hands a new transfer's handle to C.
func openResult(outHandle *C.int64_t, outErr **C.char, open func() (int64, error)) C.int {
	if outHandle == nil {
		return transferResult(outErr, api.TransferFailed, errors.New("no handle pointer"))
	}
	*outHandle = 0
	handle, err := open()
	if err != nil {
		return transferResult(outErr, api.TransferFailed, err)
	}
	*outHandle = C.int64_t(handle)
	return api.TransferOK
}

// Opens path for a streaming download. On 0, *outHandle identifies the
// transfer, which onedrive_close ends. On 1, *outHandle is 0 and nothing is open.
//
// Every transfer export that takes outErr leaves it untouched on success and
// otherwise, if it is not NULL, sets it to a message the caller frees with
// onedrive_free.
//
//export onedrive_open_read
func onedrive_open_read(mountID C.int, path *C.char, outHandle *C.int64_t, outErr **C.char) C.int {
	return openResult(outHandle, outErr, func() (int64, error) {
		return streams.OpenRead(int(mountID), stringFromC(path))
	})
}

// Reads the next bytes of a download into buf, which holds size bytes. A call
// may store fewer than size, and stores at most 256 KiB. Returns:
//
//	0  *outLen bytes were stored
//	1  failure: what was delivered so far is a prefix of the file, never the
//	   file, and every later read fails too
//	2  the end: the whole file has been delivered, and *outLen is 0
//
// The handle stays open until onedrive_close, whatever this returns.
//
//export onedrive_read
func onedrive_read(handle C.int64_t, buf *C.char, size C.size_t, outLen *C.size_t, outErr **C.char) C.int {
	if outLen == nil {
		status, err := streams.RefuseRead(int64(handle), errors.New("no length pointer"))
		return transferResult(outErr, status, err)
	}
	*outLen = 0
	p, err := transferBuffer(buf, size)
	if err != nil {
		status, err := streams.RefuseRead(int64(handle), err)
		return transferResult(outErr, status, err)
	}
	n, status, err := streams.Read(int64(handle), p)
	*outLen = C.size_t(n)
	return transferResult(outErr, status, err)
}

// Reads up to size bytes of an open download starting at offset into buf,
// without moving the sequential read position. Returns:
//
//	0  *outLen bytes were stored, from offset onward
//	1  failure
//	2  no bytes remain: offset is at or past the end of the file
//	3  the mount's driver does not support random-access reads
//
// The handle stays open until onedrive_close, whatever this returns.
//
//export onedrive_read_at
func onedrive_read_at(handle C.int64_t, offset C.int64_t, buf *C.char, size C.size_t, outLen *C.size_t, outErr **C.char) C.int {
	if outLen == nil {
		return transferResult(outErr, api.TransferFailed, errors.New("no length pointer"))
	}
	*outLen = 0
	p, err := transferBuffer(buf, size)
	if err != nil {
		return transferResult(outErr, api.TransferFailed, err)
	}
	n, status, err := streams.ReadAt(int64(handle), int64(offset), p)
	*outLen = C.size_t(n)
	return transferResult(outErr, status, err)
}

// Opens path for a streaming upload, which creates or replaces the file. On 0,
// *outHandle identifies the transfer, which onedrive_commit or onedrive_abort ends.
//
//export onedrive_open_write
func onedrive_open_write(mountID C.int, path *C.char, outHandle *C.int64_t, outErr **C.char) C.int {
	return openResult(outHandle, outErr, func() (int64, error) {
		return streams.OpenWrite(int(mountID), stringFromC(path))
	})
}

// Writes all size bytes of data to an upload. Returns 0, or 1 when they were
// not all accepted: the upload can then only be aborted. The caller keeps
// data; nothing is retained after the call returns.
//
//export onedrive_write
func onedrive_write(handle C.int64_t, data *C.char, size C.size_t, outErr **C.char) C.int {
	p, err := transferBuffer(data, size)
	if err != nil {
		status, err := streams.RefuseWrite(int64(handle), err)
		return transferResult(outErr, status, err)
	}
	status, err := streams.Write(int64(handle), p)
	return transferResult(outErr, status, err)
}

// Publishes an upload and releases its handle. Only 0 means the file was
// written. On 1 the upload failed and the handle is released all the same; a
// handle that names a download is refused and stays open.
//
//export onedrive_commit
func onedrive_commit(handle C.int64_t, outErr **C.char) C.int {
	status, err := streams.Commit(int64(handle))
	return transferResult(outErr, status, err)
}

// Abandons a transfer, publishing nothing, and releases its handle. Returns:
//
//	0  the remote file is as it was before the transfer was opened
//	1  failure, or no such transfer
//	2  the remote file may be partly written: this driver sends an upload's
//	   bytes as they are written (FTP, SFTP, SMB)
//
//export onedrive_abort
func onedrive_abort(handle C.int64_t, outErr **C.char) C.int {
	status, err := streams.Abort(int64(handle))
	return transferResult(outErr, status, err)
}

// Ends a download and releases its handle. Returns 0, or 1 on failure or no
// such transfer. A handle that names an upload is refused and stays open: end
// it with onedrive_commit or onedrive_abort.
//
//export onedrive_close
func onedrive_close(handle C.int64_t, outErr **C.char) C.int {
	status, err := streams.Close(int64(handle))
	return transferResult(outErr, status, err)
}

// Opens a paged listing of the directory at path. On 0, *outHandle identifies
// it, and onedrive_close_list ends it. A path that cannot be listed is reported
// by the first onedrive_list_next.
//
//export onedrive_open_list
func onedrive_open_list(mountID C.int, path *C.char, outHandle *C.int64_t, outErr **C.char) C.int {
	return openResult(outHandle, outErr, func() (int64, error) {
		return streams.OpenList(int(mountID), stringFromC(path))
	})
}

// Returns the next entries of a listing, at most limit of them and never more
// than 1000; a limit below 1 means 1000. Returns:
//
//	0  *outJSON is a non-empty JSON array of FileInfo, which the caller frees
//	   with onedrive_free
//	1  failure: the entries already returned are real, and the directory has
//	   not been listed whole
//	2  the end: every entry has been returned
//
// *outJSON is NULL unless this returns 0. The handle stays open until
// onedrive_close_list, whatever this returns.
//
//export onedrive_list_next
func onedrive_list_next(handle C.int64_t, limit C.int, outJSON **C.char, outErr **C.char) C.int {
	if outJSON == nil {
		return transferResult(outErr, api.TransferFailed, errors.New("no result pointer"))
	}
	*outJSON = nil
	entries, status, err := streams.ListNext(int64(handle), int(limit))
	if status == api.TransferOK {
		*outJSON = jsonToC(entries)
	}
	return transferResult(outErr, status, err)
}

// Ends a listing, requesting no further page, and releases its handle.
// Returns 0, or 1 when there is no such listing.
//
//export onedrive_close_list
func onedrive_close_list(handle C.int64_t, outErr **C.char) C.int {
	status, err := streams.CloseList(int64(handle))
	return transferResult(outErr, status, err)
}
