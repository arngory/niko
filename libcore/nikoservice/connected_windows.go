//go:build windows

package nikoservice

import (
	"golang.org/x/sys/windows"
)

// fileID is which file a name is: its volume's serial number and its index there (NTFS's file reference number: a new
// file, a new number; ReplaceFile's result has the replacement's).
type fileID struct {
	volume uint32
	index  uint64
}

// traceOf reads a file's trace (fileTrace, connected.go) from a handle of its own, so the index is of the file the
// name has now. os.Stat does not read it on Windows: os.SameFile reads it the first time it compares, by the name, from
// whatever file has the name then ("on other systems the decision may be based on the path names"), so two os.Stat of
// one name were always the same file, and a stop right after a failed start, written in the same tick of the clock,
// went unseen. The handle asks for no access to the file's data and shares all: it is held only for the read.
func traceOf(path string) (fileTrace, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fileTrace{}, err
	}
	handle, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return fileTrace{}, err
	}
	defer windows.CloseHandle(handle)
	var data windows.ByHandleFileInformation
	if err = windows.GetFileInformationByHandle(handle, &data); err != nil {
		return fileTrace{}, err
	}
	return fileTrace{
		file:    fileID{volume: data.VolumeSerialNumber, index: uint64(data.FileIndexHigh)<<32 | uint64(data.FileIndexLow)},
		written: data.LastWriteTime.Nanoseconds(),
		size:    int64(data.FileSizeHigh)<<32 | int64(data.FileSizeLow),
	}, nil
}
