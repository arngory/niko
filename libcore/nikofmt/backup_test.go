package nikofmt

import (
	"encoding/json"
	"os"
	"testing"
)

// The backup the app writes for a computer (DesktopBackupGoldenTest.kt): each profile's bean is read as the daemon's
// SaveProfile reads it, strictly, and shares the same JSON again.
func TestGoldenDesktopBackup(t *testing.T) {
	raw, err := os.ReadFile("../../shared/golden/backup/desktop.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Profiles []struct {
			Type     string
			BeanJSON string `json:"beanJson"`
		}
	}
	if err = json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Profiles) < 14 {
		t.Fatalf("%d profiles, not one of each type", len(file.Profiles))
	}
	seen := map[string]bool{}
	for _, profile := range file.Profiles {
		seen[profile.Type] = true
		bean, err := DecodeBean(profile.Type, []byte(profile.BeanJSON))
		if err != nil {
			t.Errorf("%s: %v", profile.Type, err)
			continue
		}
		again, err := json.Marshal(bean)
		if err != nil {
			t.Fatal(err)
		}
		if diff := jsonDifferences(t, []byte(profile.BeanJSON), again); diff != "" {
			t.Errorf("%s: %s", profile.Type, diff)
		}
	}
	if !seen["chain"] || !seen["shadowtls"] {
		t.Error("no chain or no ShadowTLS")
	}
}
