//go:build !(linux && !android) && !windows

package nikonet

import "errors"

// Watcher follows the network of a computer; no other system's yet.
type Watcher struct{}

func Watch(_, _ func()) (*Watcher, error) { return nil, errors.New("not on this system") }
func (w *Watcher) Close()                 {}
func (w *Watcher) Now() Network           { return Network{} }
