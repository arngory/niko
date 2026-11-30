package main

import (
	"fmt"
	"strings"
)

// The messages are the window's languages (arngory/niko-desktop, lib/l10n/strings.dart): Russian for a Russian
// locale, English otherwise. The daemon's own words (its errors, the task's lines, the core's log) are as it gives
// them.

// russian: the locale is Russian, as the C library takes it: LC_ALL, else LC_MESSAGES, else LANG.
func russian(getenv func(string) string) bool {
	for _, name := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if value := getenv(name); value != "" {
			return strings.HasPrefix(value, "ru")
		}
	}
	return false
}

// t is a message in the run's language.
func (a *app) t(en, ru string) string {
	if a.ru {
		return ru
	}
	return en
}

// say writes a line to stdout: what the command answers.
func (a *app) say(en, ru string, args ...any) {
	fmt.Fprintf(a.stdout, a.t(en, ru)+"\n", args...)
}

// note writes a line to stderr: a step, a warning or a hint, beside the answer.
func (a *app) note(en, ru string, args ...any) {
	fmt.Fprintf(a.stderr, a.t(en, ru)+"\n", args...)
}

// fail is an error in the run's language.
func (a *app) fail(en, ru string, args ...any) error {
	return fmt.Errorf(a.t(en, ru), args...)
}
