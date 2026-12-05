package nikorules

// Store is the lists on disk and their state: the accepted version of the epoch, the manifest in use, the sets, the
// freshness and the check against GitHub. Its fields are its own; the callers hold a pointer and use its methods.
type Store struct{}

// Open opens the store in dir, making it when it is not there, with the trust of the build, the clock, and the check
// that a file is a rule-set the core loads (libcore/ruleset's, given as a function: this package imports no core). A
// stub until the store is written.
func Open(dir string, t Trust, c Clock, checkSRS func(path string) (kinds int, err error)) (*Store, error) {
	return nil, ErrNotImplemented
}
