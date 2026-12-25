package nikostore

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// The schema of store.json (§4, «Смена схемы и копии»): its "schema" says which layout it is. An older file is
// migrated forward when the store opens, after a copy of it goes to backup/<schema>-<date>/; a newer one (a downgrade
// of Niko) is refused and left as it is.

// migration takes store.json, decoded to its top-level fields, from the schema before it to its own. migrations[i]
// takes schema i+1 to i+2.
type migration func(document map[string]json.RawMessage) error

// migrations: a layout change adds one here and a fixture of the old layout to the tests (schema_test.go).
//
// The first one after a release for computers (1.71.0) has more to do: the daemon opens, so migrates, every store before
// its service counts as running, and where it then fails to start, the Windows installer puts the version before back
// (niko-desktop's packaging/windows/niko.nsi, PutBack), which cannot read them. Either the migration waits until the
// service runs, or PutBack takes store.json back from backup/<schema>-<date>/.
var migrations = []migration{
	// 1 to 2: a subscription's group holds its subscription (subscription.go). Schema 1 could hold no subscription's
	// group, its SaveGroup refused them; a group of type 1 there, which no build wrote, becomes a basic one. The schema
	// itself says that a build of schema 1 must not open the store: it would write the subscriptions away.
	func(document map[string]json.RawMessage) error {
		var groups []map[string]json.RawMessage
		if err := json.Unmarshal(document["groups"], &groups); err != nil {
			return err
		}
		for _, g := range groups {
			if t := string(g["type"]); t != "" && t != "0" {
				if _, ok := g["subscription"]; !ok {
					delete(g, "type")
				}
			}
		}
		data, err := json.Marshal(groups)
		document["groups"] = data
		return err
	},
	// 2 to 3: the route rules (rules.go), none yet. The schema says that a build of schema 2 must not open the store:
	// it would write the rules away.
	func(document map[string]json.RawMessage) error {
		document["rules"] = json.RawMessage("[]")
		document["next_rule"] = json.RawMessage("1")
		return nil
	},
	// 3 to 4: the raycontrol nodes and the client keys of registrations under way (nodes.go), none yet; a node's
	// group is named by its id ("node"). The schema says that a build of schema 3 must not open the store: it would
	// write the nodes and their keys away.
	func(document map[string]json.RawMessage) error {
		document["nodes"] = json.RawMessage("[]")
		document["pending_registrations"] = json.RawMessage("{}")
		return nil
	},
	// 4 to 5: a TUIC profile's congestion control "cubic" becomes "bbr", BBR v1 (owner, 2026-12-05). cubic was the
	// default of every bean and link until 1.69.3, and a bean tells no default from a choice; a store of schema 5 keeps
	// cubic, picked again. The schema says that a build of schema 4 must not open the store: nothing of it would be
	// lost there, but it is the only mark that the profiles have been through this once.
	func(document map[string]json.RawMessage) error {
		if document["profiles"] == nil {
			return nil
		}
		var profiles []map[string]json.RawMessage
		if err := json.Unmarshal(document["profiles"], &profiles); err != nil {
			return err
		}
		for _, p := range profiles {
			if string(p["type"]) != `"tuic"` {
				continue
			}
			var bean map[string]json.RawMessage
			if err := json.Unmarshal(p["bean"], &bean); err != nil {
				return err
			}
			if string(bean["congestionController"]) != `"cubic"` {
				continue
			}
			bean["congestionController"] = json.RawMessage(`"bbr"`)
			data, err := json.Marshal(bean)
			if err != nil {
				return err
			}
			p["bean"] = data
		}
		data, err := json.Marshal(profiles)
		document["profiles"] = data
		return err
	},
}

// Schema is the layout every store is migrated to when it opens: the first, and one more for each migration there is.
func Schema() int { return 1 + len(migrations) }

// newestSchema is the layout after Schema, written only for a store that needs it (state.schema): one with a group that
// goes through another profile, or with a profile of a kind that Niko for computers 0.1.0 does not read, a chain or
// ShadowTLS. That version would drop the group's hop with its first write and connect past it. Nothing of the layout
// changes, so there is no migration: a store without them opens there as before, and the installer may still put that
// version back (above). The next migration takes this number, so it comes with one of nothing before it.
func newestSchema() int { return Schema() + 1 }

func (st *state) schema() int {
	for _, g := range st.groups {
		if g.FrontProxy != 0 || g.LandingProxy != 0 {
			return newestSchema()
		}
	}
	for _, r := range st.profiles {
		if r.typ == "chain" || r.typ == "shadowtls" {
			return newestSchema()
		}
	}
	return Schema()
}

// ErrNewerSchema is a store written by a newer Niko: this one does not open it, nor write over it.
var ErrNewerSchema = errors.New("the store is of a newer Niko than this one")

// errNoSchema is a store.json without its schema: not the store's.
var errNoSchema = errors.New("store.json has no schema")

// schemaOf is the schema a store.json says it is.
func schemaOf(data []byte) (int, error) {
	var head struct {
		Schema int `json:"schema"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return 0, err
	}
	if head.Schema < 1 {
		return 0, errNoSchema
	}
	return head.Schema, nil
}

// migrate takes a store.json of schema from to the current one.
func migrate(data []byte, from int) ([]byte, error) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	for schema := from; schema < Schema(); schema++ {
		if err := migrations[schema-1](document); err != nil {
			return nil, fmt.Errorf("schema %d to %d: %w", schema, schema+1, err)
		}
		document["schema"] = json.RawMessage(strconv.Itoa(schema + 1))
	}
	return json.Marshal(document)
}
