package nikoconf

import (
	"testing"

	"libcore/nikofmt"
)

// A login chosen to be none sends none, though the bean still has the password there was.
func TestSSHLogin(t *testing.T) {
	password, key := "left-password", "left-key"
	for auth, want := range map[int][2]any{
		nikofmt.SSHAuthNone:       {"", nil},
		nikofmt.SSHAuthPassword:   {password, nil},
		nikofmt.SSHAuthPrivateKey: {nil, key},
	} {
		b := &nikofmt.SSHBean{AuthType: &auth, Password: &password, PrivateKey: &key}
		b.InitializeDefaultValues()
		o := sshOutbound(b)
		if o["password"] != want[0] || o["private_key"] != want[1] {
			t.Error(auth, ": ", o)
		}
	}
}
