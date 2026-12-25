package nikostore

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// HomeNetwork is a network the user trusts for the direct link of their devices (raycontrol docs/spec/lan-v1.md §3): what
// it is known by (nikonet's Network.Key) and the name the user gave it.
type HomeNetwork struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

const (
	maxHomeNetworks    = 100
	maxHomeNetworkName = 64
)

// HomeNetworks are the networks the user trusts, in the order they were added.
func (s *Store) HomeNetworks() []HomeNetwork {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.settings.homes)
}

// TrustNetwork adds a network, or gives one that is there another name. ErrInvalid for none, a name of nothing or a
// control character, or too many.
func (s *Store) TrustNetwork(n HomeNetwork) error {
	n.Name = strings.TrimSpace(n.Name)
	if n.Key == "" || len(n.Key) > 100 {
		return fmt.Errorf("%w: no such network", ErrInvalid)
	}
	if n.Name == "" || utf8.RuneCountInString(n.Name) > maxHomeNetworkName || strings.ContainsFunc(n.Name, unicode.IsControl) {
		return fmt.Errorf("%w: a network's name is 1 to %d characters of one line", ErrInvalid, maxHomeNetworkName)
	}
	return s.changeHomes(func(homes []HomeNetwork) ([]HomeNetwork, error) {
		if at := slices.IndexFunc(homes, func(h HomeNetwork) bool { return h.Key == n.Key }); at >= 0 {
			homes[at] = n
			return homes, nil
		}
		if len(homes) >= maxHomeNetworks {
			return nil, fmt.Errorf("%w: more than %d networks", ErrInvalid, maxHomeNetworks)
		}
		return append(homes, n), nil
	})
}

// ForgetNetwork takes a network off the list. ErrNotFound.
func (s *Store) ForgetNetwork(key string) error {
	return s.changeHomes(func(homes []HomeNetwork) ([]HomeNetwork, error) {
		at := slices.IndexFunc(homes, func(h HomeNetwork) bool { return h.Key == key })
		if at < 0 {
			return nil, fmt.Errorf("%w: no such network", ErrNotFound)
		}
		return slices.Delete(homes, at, at+1), nil
	})
}

func (s *Store) changeHomes(change func([]HomeNetwork) ([]HomeNetwork, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	homes, err := change(slices.Clone(s.settings.homes))
	if err != nil {
		return err
	}
	next := *s.settings
	next.homes = homes
	if err = s.writeSettings(&next); err != nil {
		return err
	}
	s.settings = &next
	s.tell(Change{Kind: KindSettings})
	return nil
}
