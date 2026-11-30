//go:build windows

package main

import (
	"os"
)

// ownDirectory: on Windows nikoctl keeps nothing (the daemon sets the system proxy), and a profile's directory is its
// user's by its ACL.
func ownDirectory(os.FileInfo) bool { return true }
