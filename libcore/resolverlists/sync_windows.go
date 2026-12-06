//go:build windows

package resolverlists

// syncDir: Windows has no call to sync a directory, and its rename is as durable as the file system makes it.
func syncDir(string) error { return nil }
