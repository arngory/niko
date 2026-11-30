//go:build linux

package main

import (
	"os"
)

// platformProxy is the desktop's proxy settings of the user who runs nikoctl; root has none of a user's to change.
func platformProxy(a *app) (systemProxy, error) {
	if os.Geteuid() == 0 {
		return nil, a.fail("the system proxy is your user's: run nikoctl proxy as your user, not as root",
			"системный прокси — вашего пользователя: запускайте nikoctl proxy от своего имени, не от root")
	}
	return newDesktopProxy(), nil
}
