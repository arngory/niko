// Package insecure is the switch that lets a gittags.Source read from an http:// address. It is off, and only
// gittagstest, the fake GitHub of the tests, turns it on; internal to gittags so that nothing else can.
package insecure

import "sync/atomic"

// Allowed says whether an http:// base address is taken: false in every build, true once a test has started a fake
// server.
var Allowed atomic.Bool
