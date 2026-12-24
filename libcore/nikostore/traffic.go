package nikostore

import (
	"maps"
	"slices"
)

// Traffic is what went through a profile since it is here, as the app's ProxyEntity keeps its tx and rx: bytes. It may
// be lost, as the tests may: state.json holds it, and a profile deleted takes its own with it.
type Traffic struct {
	Up   int64 `json:"up,omitempty"`
	Down int64 `json:"down,omitempty"`
}

// AddTraffic adds to these profiles' traffic, those of profiles there are. No change is told: who counts says it.
func (s *Store) AddTraffic(more map[int64]Traffic) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := maps.Clone(s.traffic)
	if next == nil {
		next = map[int64]Traffic{}
	}
	added := false
	for id, t := range more {
		if s.state.profiles[id] == nil || t == (Traffic{}) {
			continue
		}
		was := next[id]
		next[id] = Traffic{Up: was.Up + t.Up, Down: was.Down + t.Down}
		added = true
	}
	if !added {
		return nil
	}
	return s.setTraffic(next)
}

// ClearTraffic forgets the traffic of a group's profiles.
func (s *Store) ClearTraffic(group int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g, _ := s.state.group(group); g.ID == 0 {
		return ErrNotFound
	}
	next := maps.Clone(s.traffic)
	var ids []int64
	for id := range s.traffic {
		if row := s.state.profiles[id]; row != nil && row.group == group {
			delete(next, id)
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if err := s.setTraffic(next); err != nil {
		return err
	}
	slices.Sort(ids)
	s.tell(Change{Kind: KindTraffic, IDs: ids})
	return nil
}

func (s *Store) setTraffic(next map[int64]Traffic) error {
	previous := s.traffic
	s.traffic = next
	if err := s.writeSelected(s.state.selected); err != nil {
		s.traffic = previous
		return err
	}
	return nil
}
