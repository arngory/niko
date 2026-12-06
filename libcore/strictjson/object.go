package strictjson

// Object is a parsed JSON object (a value of Parse that is a map) and what it is, for the errors: the typed reading
// of its keys that the decoders of the signed files share. "A known key that is null or of the wrong type, a
// required key missing" refuses the file (RELEASES.md §2.2, FORMAT.md §4): each accessor here answers ErrMalformed
// for a key that is missing, null or of another type than the one asked for. A key a decoder does not ask for is
// ignored, "unknown keys of valid grammar are ignored at every level".
type Object struct {
	keys  map[string]any
	where string
}

// ObjectOf is value as an Object, or ErrMalformed when it is not a JSON object; where names it in the errors
// ("the manifest", "resolvers[3].endpoints[0]").
func ObjectOf(value any, where string) (Object, error) {
	keys, ok := value.(map[string]any)
	if !ok {
		return Object{}, Malformed("%s is not an object", where)
	}
	return Object{keys, where}, nil
}

// Where is how the object was named to ObjectOf.
func (o Object) Where() string { return o.where }

// Has says whether the key is there, whatever its value (null included).
func (o Object) Has(key string) bool {
	_, ok := o.keys[key]
	return ok
}

// Integer is the key's value when it is a number: the parser has held every number to be a plain decimal integer of
// at most 2^53.
func (o Object) Integer(key string) (uint64, error) {
	value, ok := o.keys[key].(uint64)
	if !ok {
		return 0, Malformed("%s: %q is not an integer", o.where, key)
	}
	return value, nil
}

// Text is the key's value when it is a string.
func (o Object) Text(key string) (string, error) {
	text, ok := o.keys[key].(string)
	if !ok {
		return "", Malformed("%s: %q is not a string", o.where, key)
	}
	return text, nil
}

// Bool is the key's value when it is true or false.
func (o Object) Bool(key string) (bool, error) {
	value, ok := o.keys[key].(bool)
	if !ok {
		return false, Malformed("%s: %q is not a boolean", o.where, key)
	}
	return value, nil
}

// List is the key's value when it is an array.
func (o Object) List(key string) ([]any, error) {
	list, ok := o.keys[key].([]any)
	if !ok {
		return nil, Malformed("%s: %q is not an array", o.where, key)
	}
	return list, nil
}

// Texts is the key's value when it is an array of strings; empty, never nil.
func (o Object) Texts(key string) ([]string, error) {
	list, err := o.List(key)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		text, ok := item.(string)
		if !ok {
			return nil, Malformed("%s: %q holds what is not a string", o.where, key)
		}
		out = append(out, text)
	}
	return out, nil
}

// Integers is the key's value when it is an array of numbers; empty, never nil.
func (o Object) Integers(key string) ([]uint64, error) {
	list, err := o.List(key)
	if err != nil {
		return nil, err
	}
	out := make([]uint64, 0, len(list))
	for _, item := range list {
		number, ok := item.(uint64)
		if !ok {
			return nil, Malformed("%s: %q holds what is not an integer", o.where, key)
		}
		out = append(out, number)
	}
	return out, nil
}

// Object is the key's value when it is an object, named by the key under the parent's name.
func (o Object) Object(key string) (Object, error) {
	value, ok := o.keys[key].(map[string]any)
	if !ok {
		return Object{}, Malformed("%s: %q is not an object", o.where, key)
	}
	return Object{value, o.where + "." + key}, nil
}

// Keys is the object's keys in no order: for a value that is a map of unknown keys (the "also" of resolvers.json).
func (o Object) Keys() []string {
	out := make([]string, 0, len(o.keys))
	for key := range o.keys {
		out = append(out, key)
	}
	return out
}
