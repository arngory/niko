package nikostore

import (
	"encoding/json"
	"fmt"
	"slices"

	"libcore/nikofmt"
)

// Profiles that go through others: a chain (nikofmt.ChainBean), and a group's front and landing proxies. A hop deleted
// later stays named by its id, which is never given again: the connection is then refused, not made without it
// (nikoservice's connectInput).

// maxHops is the most a chain has, those of the chains inside it counted.
const maxHops = 16

// checkChain is a chain to save as a profile (id, 0 for a new one): two hops at the least, each there, none twice, none a
// whole config, and not itself among them.
func (st *state) checkChain(id int64, chain *nikofmt.ChainBean) error {
	if len(chain.Proxies) < 2 {
		return fmt.Errorf("%w: a chain has two profiles at the least", ErrInvalid)
	}
	seen := map[int64]bool{}
	var walk func(proxies, above []int64) error
	walk = func(proxies, above []int64) error {
		for _, hop := range proxies {
			r := st.profiles[hop]
			switch {
			case slices.Contains(above, hop):
				return fmt.Errorf("%w: the chain goes through itself", ErrInvalid)
			case r == nil:
				return fmt.Errorf("%w: profile %d of the chain is not there", ErrInvalid, hop)
			case seen[hop]:
				return fmt.Errorf("%w: profile %d is in the chain twice", ErrInvalid, hop)
			case len(seen) == maxHops:
				return fmt.Errorf("%w: over %d profiles in a chain", ErrInvalid, maxHops)
			}
			seen[hop] = true
			switch bean := r.decoded().(type) {
			case *nikofmt.ChainBean:
				if err := walk(bean.Proxies, append(slices.Clone(above), hop)); err != nil {
					return err
				}
			case *nikofmt.ConfigBean:
				if wholeConfig(bean) {
					return fmt.Errorf("%w: profile %d is a whole config, not a hop", ErrInvalid, hop)
				}
			}
		}
		return nil
	}
	return walk(chain.Proxies, []int64{id})
}

// checkHops are a group's front and landing proxies to save: profiles that are there, each one server. What the group has
// already is let be, gone or not.
func (st *state) checkHops(old Group, front, landing int64) error {
	check := func(id, had int64) error {
		if id == 0 || id == had {
			return nil
		}
		r := st.profiles[id]
		if r == nil {
			return fmt.Errorf("%w: profile %d, to go through, is not there", ErrInvalid, id)
		}
		switch bean := r.decoded().(type) {
		case *nikofmt.ChainBean:
			return fmt.Errorf("%w: a group goes through one profile, not a chain", ErrInvalid)
		case *nikofmt.ConfigBean:
			if wholeConfig(bean) {
				return fmt.Errorf("%w: profile %d is a whole config, not a hop", ErrInvalid, id)
			}
		}
		return nil
	}
	if front != 0 && front == landing {
		return fmt.Errorf("%w: one profile both before and after the group's", ErrInvalid)
	}
	if err := check(front, old.FrontProxy); err != nil {
		return err
	}
	return check(landing, old.LandingProxy)
}

func wholeConfig(b *nikofmt.ConfigBean) bool { return b.Type == nil || *b.Type == 0 }

// decoded is the record's bean, read as leniently as its name is (display); nil for one that does not read.
func (r *record) decoded() nikofmt.Bean {
	bean, err := nikofmt.NewBean(r.typ)
	if err != nil || json.Unmarshal(r.bean, bean) != nil {
		return nil
	}
	return bean
}
