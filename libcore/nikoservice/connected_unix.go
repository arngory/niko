//go:build !windows

package nikoservice

import (
	"errors"
	"os"
	"syscall"
)

// fileID is which file a name is: its device and inode.
type fileID struct {
	device, inode uint64
}

// traceOf reads a file's trace (fileTrace, connected.go): os.Stat's device and inode are the file's, read with it.
func traceOf(path string) (fileTrace, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileTrace{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileTrace{}, errors.New("no inode for " + path)
	}
	return fileTrace{
		file:    fileID{device: uint64(stat.Dev), inode: uint64(stat.Ino)},
		written: info.ModTime().UnixNano(),
		size:    info.Size(),
	}, nil
}
