package nikorules

import "context"

// Sync brings the store in step with a node's field after its subscription was stored: the manifest and the
// timestamp the field names, verified in the order of FORMAT.md §9, and the sets its rules need, each from the first
// of sources that has the file the manifest names. It answers the status after. A stub until the sync is written.
func (s *Store) Sync(ctx context.Context, node string, f *Field, sources []Source) Status {
	return Status{}
}

// Plan is the node's plan as the last Sync left it; the empty plan while Active is false. A stub until the sync is
// written.
func (s *Store) Plan(node string) Plan {
	return Plan{}
}
