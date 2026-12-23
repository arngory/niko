package nikosig

import (
	"encoding/base64"
	"testing"
	"testing/fstest"
)

func TestPinnedKey(t *testing.T) {
	k := newMLKey(t, 1)
	text := base64.StdEncoding.EncodeToString(k.pub.key.Bytes()) + "\n"
	there := fstest.MapFS{"k.pub": {Data: []byte(text)}}
	if keys, err := PinnedKey(there, "k.pub", k.pub.KeyID()); err != nil || len(keys) != 1 || keys[0].KeyID() != k.pub.KeyID() {
		t.Fatalf("%v %v", keys, err)
	}
	// no key yet: no file and no ID
	if keys, err := PinnedKey(fstest.MapFS{}, "k.pub", ""); keys != nil || err != nil {
		t.Fatalf("%v %v", keys, err)
	}
	// anything else is an error, never a shorter list
	for name, c := range map[string]struct {
		fs fstest.MapFS
		id string
	}{
		"an ID with no file":       {fstest.MapFS{}, k.pub.KeyID()},
		"a file with no ID":        {there, ""},
		"another key's ID":         {there, newMLKey(t, 2).pub.KeyID()},
		"a file that is not a key": {fstest.MapFS{"k.pub": {Data: []byte("x")}}, k.pub.KeyID()},
		"an empty file":            {fstest.MapFS{"k.pub": {}}, k.pub.KeyID()},
	} {
		if keys, err := PinnedKey(c.fs, "k.pub", c.id); err == nil || keys != nil {
			t.Errorf("%s: %v %v", name, keys, err)
		}
	}
}
