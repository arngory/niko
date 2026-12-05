package nikorules

// Resolve is what the field's enforce rules come to on this device (rules-v1 §6, §7.4): each rule's set found by name
// in the client's own manifest m (its kind and country from there, never from the node), the files in have, the relays
// of the node. It is a pure function. A stub until the resolution is written: it answers the empty plan.
func Resolve(f *Field, m *Manifest, have Have, relays []RelayInfo) Plan {
	return Plan{}
}
