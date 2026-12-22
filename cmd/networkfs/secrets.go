package main

/*
#include <stddef.h>
*/
import "C"

// Not implemented yet: every mount is refused.
//
//export networkfs_mount_secrets
func networkfs_mount_secrets(mountID C.int, driverType C.int, configJSON *C.char, keys **C.char, values **C.char, count C.size_t, outErr **C.char) C.int {
	return 1
}
