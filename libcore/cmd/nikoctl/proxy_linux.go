//go:build linux

package main

import (
	"os"
)

// runningAsRoot: nikoctl runs as root, whose desktop settings are not the user's (a test's own).
var runningAsRoot = func() bool { return os.Geteuid() == 0 }

// platformProxy is the desktop's proxy settings of the user who runs nikoctl; root has none of a user's to change.
func platformProxy(a *app) (systemProxy, error) {
	if runningAsRoot() {
		user := a.getenv("SUDO_USER")
		if user == "" {
			user = a.t("your user", "своего пользователя")
		}
		return nil, a.fail("the system proxy is your user's: run nikoctl proxy as %s, not as root",
			"системный прокси — вашего пользователя: запускайте nikoctl proxy от имени %s, не от root", user)
	}
	return newDesktopProxy(), nil
}
