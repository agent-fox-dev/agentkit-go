//go:build !windows

package main

import (
	"io/fs"
	"syscall"
)

// fileOwner is the UID that owns the file fi describes, and whether the
// platform says.
func fileOwner(fi fs.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
