// cmd/networkfs/stream_if.go - Conditional streaming upload exports.
//
// The same two exports are in both archives that mount WebDAV, the one driver
// that can enforce a condition; scripts/tests/stream-exports.sh holds the
// copies together.

package main

/*
#include <stdint.h>
*/
import "C"

import "errors"

// Opens path for a streaming upload that replaces the file only if it is still
// at revision when committed; an empty or NULL revision uploads only if nothing
// is at path. Write it with networkfs_write, and end it with networkfs_commit_if or
// networkfs_abort. Returns the conditional exports' statuses: 0 with *outHandle
// set; 1 failure; 3 the mount's driver cannot enforce the condition, so nothing
// was opened or sent. *outHandle is 0 on every non-zero return.
// Like every handle-based export, neither this nor networkfs_commit_if has a deadline.
//
//export networkfs_open_write_if
func networkfs_open_write_if(mountID C.int, path *C.char, revision *C.char, outHandle *C.int64_t, outErr **C.char) C.int {
	if outHandle == nil {
		return transferResult(outErr, conditionalFailed, errors.New("no handle pointer"))
	}
	*outHandle = 0
	handle, err := streams.OpenWriteIf(int(mountID), stringFromC(path), stringFromC(revision))
	if err == nil {
		*outHandle = C.int64_t(handle)
	}
	return transferResult(outErr, int(conditionalStatus(err)), err)
}

// Publishes a conditional upload and releases its handle. Returns:
//
//	0  the file was written; *newRevision is its revision, or NULL when the
//	   driver could not establish it (see networkfs_writefile_if_revision)
//	1  failure
//	2  precondition conflict: the file was not at the revision, and nothing
//	   was changed
//
// *newRevision is NULL on every non-zero return, newRevision may itself be
// NULL, and the caller frees the string with networkfs_free. A handle that does not
// name a conditional upload is refused and stays open.
//
//export networkfs_commit_if
func networkfs_commit_if(handle C.int64_t, newRevision **C.char, outErr **C.char) C.int {
	if newRevision != nil {
		*newRevision = nil
	}
	revision, err := streams.CommitIf(int64(handle))
	if err == nil && revision != "" && newRevision != nil {
		*newRevision = C.CString(revision)
	}
	return transferResult(outErr, int(conditionalStatus(err)), err)
}
