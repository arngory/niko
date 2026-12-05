package nikorules

import "context"

// Check is the client's own check against GitHub through the tunnel (rules-v1 §7.3): the current timestamp.json and
// the newest release tag of the build's epoch, and the alarms they raise. It runs when it is due, or at once with
// force. A stub until the check is written.
func (s *Store) Check(ctx context.Context, gh Source, force bool) Status {
	return Status{}
}
