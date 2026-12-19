package main

import "io/fs"

// fileOwner reports no owner: Windows files carry no UID.
func fileOwner(fs.FileInfo) (int, bool) { return 0, false }
