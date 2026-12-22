package main

/*
#include <stddef.h>
*/
import "C"

// Not implemented yet: every mount is refused.
//
//export onedrive_mount_secrets
func onedrive_mount_secrets(mountID C.int, configJSON *C.char, keys **C.char, values **C.char, count C.size_t, outErr **C.char) C.int {
	return 1
}
