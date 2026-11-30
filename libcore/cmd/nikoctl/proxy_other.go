//go:build !linux

package main

import (
	"runtime"
)

// runningAsRoot: only Linux's nikoctl sets a user's desktop settings itself.
var runningAsRoot = func() bool { return false }

// platformProxy: on Windows the daemon sets the system proxy for the user who connected (the fork's
// system_proxy_windows.go keeps and puts back the user's own); elsewhere nikoctl has none to set.
func platformProxy(a *app) (systemProxy, error) {
	if runtime.GOOS == "windows" {
		return nil, errDaemonProxy
	}
	return nil, a.fail("no system proxy of %s: set http_proxy and all_proxy for the programs",
		"системного прокси %s нет: задайте программам http_proxy и all_proxy", runtime.GOOS)
}
