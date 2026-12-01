//go:build cabifaults

// Fault injection for the C test harness: test/cabi/faults.c swaps this
// archive's driver for one whose transfers fail, and asks the exports what
// they report. Behind the cabifaults tag, so it is not part of the shipped
// archive.

package main

import "C"

import "github.com/antimatter-studios/go-networkfs/internal/cabifault"

var faulty = &cabifault.Driver{}

//export gdrive_inject_faults
func gdrive_inject_faults() { driver = faulty }

//export gdrive_fault_writes
func gdrive_fault_writes() C.int { return C.int(faulty.Writes) }
