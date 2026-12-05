package nikorules

// BuildTrust is what this build trusts for the lists: its epoch and the lists keys embedded in it. A stub until the
// key is pinned.
func BuildTrust() (Trust, error) {
	return Trust{}, ErrNotImplemented
}
