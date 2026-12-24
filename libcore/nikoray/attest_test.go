package nikoray

import "testing"

// TestAttestOf: the subscription's attest as the app's RayAttest reads it (app-attest-v1 §3.1).
func TestAttestOf(t *testing.T) {
	for text, want := range map[string]string{
		`{}`:                           "",
		`{"attest":null}`:              "",
		`{"attest":"strict"}`:          "",
		`{"attest":{"mode":"strict"}}`: "",
		`{"attest":{"v":2,"mode":"strict","unattested":"deny"}}`:    "",
		`{"attest":{"v":1,"mode":"off","unattested":"deny"}}`:       "",
		`{"attest":{"v":1,"mode":"later","unattested":"deny"}}`:     "",
		`{"attest":{"v":1,"mode":"consider"}}`:                      "allow",
		`{"attest":{"v":1,"mode":"strict","unattested":"allow"}}`:   "allow",
		`{"attest":{"v":1,"mode":"strict","unattested":"deny"}}`:    "deny",
		`{"attest":{"v":1,"mode":"consider","unattested":"later"}}`: "deny",
	} {
		o, err := decodeObject([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		a, got := attestOf(object(o, "attest")), ""
		if a != nil {
			got = "allow"
			if a.UnattestedDeny() {
				got = "deny"
			}
		}
		if got != want {
			t.Errorf("%s: %q, want %q", text, got, want)
		}
	}
}
