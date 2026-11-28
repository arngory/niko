package nikoupdater

import (
	"bytes"
	"os"
	"testing"

	"libcore/minisign"
)

// the ids as minisign.ParsePublicKey keeps them, in the file's byte order: the comment lines print them reversed
// (minisign 0DCF3D8664BAC261 and minisign 4521416F08AB5783)
var (
	primaryID = [8]byte{0x61, 0xC2, 0xBA, 0x64, 0x86, 0x3D, 0xCF, 0x0D}
	backupID  = [8]byte{0x83, 0x57, 0xAB, 0x08, 0x6F, 0x41, 0x21, 0x45}
)

func TestTrustedKeys(t *testing.T) {
	got, err := TrustedKeys()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%d trusted keys, want the primary and the backup", len(got))
	}
	if got[0].ID != primaryID {
		t.Errorf("the primary's id is %X, want %X", got[0].ID, primaryID)
	}
	if got[1].ID != backupID {
		t.Errorf("the backup's id is %X, want %X", got[1].ID, backupID)
	}
	if got[0].ID == got[1].ID || bytes.Equal(got[0].Key, got[1].Key) {
		t.Error("the primary and the backup are the same")
	}
}

// the window's keys are not Android's: a release signed for one platform must not pass the other's check
func TestNotAndroidKey(t *testing.T) {
	text, err := os.ReadFile("../../niko-update.pub")
	if err != nil {
		t.Fatal(err)
	}
	android, err := minisign.ParsePublicKey(string(text))
	if err != nil {
		t.Fatal(err)
	}
	got, err := TrustedKeys()
	if err != nil {
		t.Fatal(err)
	}
	for i, k := range got {
		if k.ID == android.ID || bytes.Equal(k.Key, android.Key) {
			t.Errorf("trusted key %d is Android's niko-update.pub", i)
		}
	}
}
