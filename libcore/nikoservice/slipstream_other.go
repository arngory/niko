//go:build !linux

package nikoservice

import (
	"os"
	"syscall"
)

// No slipstream client is built but for Linux (and Android): the build of a config refuses the tunnel under Windows
// (nikoconf's slipstreamHop), and nothing here is run there.

const slipstreamDirectory = ""

func slipstreamProcAttr() *syscall.SysProcAttr { return nil }

func slipstreamEnd(process *os.Process, _ bool) { _ = process.Kill() }
