//go:build !linux && !windows

package nikoservice

var tunTakes6 = func() bool { return true }
