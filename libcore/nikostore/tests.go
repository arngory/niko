package nikostore

import (
	"maps"
	"slices"
)

// The profiles' tests without a connection (slice 12, NikoService.TestProfiles): each profile's last one, as the
// app's ProxyEntity keeps its ping, status and error. They are what may be lost: state.json holds them, not
// store.json, and a profile deleted takes its test with it.

// Test statuses, the app's ProxyEntity.status.
const (
	TestUntested = 0
	// TestAvailable: it answered, in Ping ms
	TestAvailable = 1
	// TestUnreachable: no connection (a timeout, refused, no route, no such domain), or a plugin's profile
	TestUnreachable = 2
	// TestFailed: another error, Error says it
	TestFailed = 3
)

// TestResult is a profile's last test.
type TestResult struct {
	Status int `json:"status"`
	// Ping is the time in ms, with TestAvailable
	Ping int32 `json:"ping,omitempty"`
	// Error is why, with TestUnreachable and TestFailed
	Error string `json:"error,omitempty"`
	// Mode is how it was tested: the service's own number (TestRequest.Mode)
	Mode int `json:"mode,omitempty"`
}

// SetTests keeps these profiles' tests, those of profiles there are, in place of their last ones: state.json written
// once, then KindTests told with their ids.
func (s *Store) SetTests(results map[int64]TestResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := maps.Clone(s.tests)
	if next == nil {
		next = map[int64]TestResult{}
	}
	var ids []int64
	for id, result := range results {
		if s.state.profiles[id] == nil {
			continue
		}
		next[id] = result
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	previous := s.tests
	s.tests = next
	if err := s.writeSelected(s.state.selected); err != nil {
		s.tests = previous
		return err
	}
	slices.Sort(ids)
	s.tell(Change{Kind: KindTests, IDs: ids})
	return nil
}

// withTest is a profile with its last test and its traffic. Under s.mu.
func (s *Store) withTest(p Profile) Profile {
	if result, ok := s.tests[p.ID]; ok {
		p.Test = &result
	}
	p.Traffic = s.traffic[p.ID]
	return p
}
