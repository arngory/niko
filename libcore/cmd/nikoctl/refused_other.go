//go:build !windows

package main

import (
	"errors"
	"syscall"
)

// refused: nothing listens at the address (ECONNREFUSED).
func refused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }
