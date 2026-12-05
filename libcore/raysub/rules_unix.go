//go:build unix

package raysub

import "syscall"

// oNoFollow: an open whose name ends at a link fails (RulesFile's part).
const oNoFollow = syscall.O_NOFOLLOW
