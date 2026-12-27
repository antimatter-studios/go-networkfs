// cmd/networkfs/secrets.go - Mounting with credentials kept out of the config JSON.
//
// The same argument handling is in every archive, copied per binary for the
// reason main.go gives: cgo types cannot be shared between packages.
// scripts/tests/secret-exports.sh holds the copies together.

package main

/*
#include <stddef.h>
#include <string.h>
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"

	"github.com/antimatter-studios/go-networkfs/pkg/api"
)

// maxSecrets is far above what any driver takes, and bounds the arrays read
// from C when a caller's count is wrong.
const maxSecrets = 64

// secretsFromC reads the arguments of a mount with secrets. The values are
// copied into memory the returned secrets own; the caller of this function
// wipes them, and the C caller's buffers are only read. On an error there is
// nothing to wipe.
func secretsFromC(configJSON *C.char, keys, values **C.char, count C.size_t) (map[string]string, api.Secrets, error) {
	config := make(map[string]string)
	if err := jsonFromC(configJSON, &config); err != nil {
		return nil, nil, fmt.Errorf("invalid config JSON: %w", err)
	}
	if count == 0 {
		return config, nil, nil
	}
	if keys == nil || values == nil || count > maxSecrets {
		return nil, nil, fmt.Errorf("%w: the arrays are missing or longer than %d", api.ErrInvalidSecret, maxSecrets)
	}
	secrets := make(api.Secrets, int(count))
	cValues := unsafe.Slice(values, int(count))
	for i, cKey := range unsafe.Slice(keys, int(count)) {
		key := stringFromC(cKey)
		if _, twice := secrets[key]; key == "" || twice || cValues[i] == nil {
			secrets.Zero()
			return nil, nil, fmt.Errorf("%w: entry %d has no key, no value or a key given before", api.ErrInvalidSecret, i)
		}
		size := C.strlen(cValues[i])
		value := make([]byte, int(size))
		copy(value, unsafe.Slice((*byte)(unsafe.Pointer(cValues[i])), int(size)))
		secrets[key] = api.NewMemorySecret(value)
	}
	return config, secrets, nil
}

// secretsResult hands err's status to C, with its message in *outErr when the
// caller asked for one: 0 without an error, -1 for arguments that cannot be
// used, and otherwise failed.
func secretsResult(outErr **C.char, err error, failed C.int) C.int {
	if err == nil {
		return 0
	}
	if outErr != nil {
		setOutString(outErr, err.Error())
	}
	if errors.Is(err, api.ErrInvalidSecret) {
		return -1
	}
	return failed
}

// --- export ----------------------------------------------------------------

// Mounts as networkfs_mount does, with credentials kept out of configJSON. keys and
// values are arrays of count NUL-terminated strings: values[i] is the
// credential for the config key keys[i], such as "pass". A key may not also
// be in configJSON, and a value may not be empty.
//
// The caller owns both arrays and every string in them. They are only read,
// and only until this returns, whatever it returns; the caller then wipes the
// values. The library wipes the byte buffers it copied them into, but not the
// strings it hands to the protocol library, which live as long as the mount
// or longer. The mount exports return no secret in JSON or in a message of
// their own; the explicit *_get_refresh_token export is the exception.
//
// Returns: 0 on success, 1 on unknown driver type, 2 on mount failure, -1 on
// arguments that cannot be used.
// If outErr is not NULL, a failure sets it to a message to free with
// networkfs_free; success leaves it untouched.
//
//export networkfs_mount_secrets
func networkfs_mount_secrets(mountID C.int, driverType C.int, configJSON *C.char, keys **C.char, values **C.char, count C.size_t, outErr **C.char) C.int {
	config, secrets, err := secretsFromC(configJSON, keys, values, count)
	if err != nil {
		return secretsResult(outErr, err, -1)
	}
	defer secrets.Zero()
	return mountConfig(mountID, driverType, config, secrets, outErr)
}
