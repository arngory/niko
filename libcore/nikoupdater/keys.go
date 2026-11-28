// Package nikoupdater is the desktop daemon's update check. For now it holds only the minisign public keys the
// window's releases are signed with (docs/guide/release.md, «Ключи обновлений компьютера»): their own pair, not
// Android's niko-update.pub. The keys are embedded at build time; nothing replaces them at run time.
package nikoupdater

import (
	_ "embed"
	"fmt"

	"libcore/minisign"
)

// the primary signs the window's releases; the backup's secret stays offline, so that losing or replacing the
// primary does not leave every installed daemon without a key it trusts
var (
	//go:embed niko-desktop-update.pub
	primaryPub string
	//go:embed niko-desktop-backup.pub
	backupPub string
)

// TrustedKeys is the keys an update of the window must be signed with, in order: the primary, then the backup. An
// embedded file that does not parse is an error, never a shorter list.
func TrustedKeys() ([]minisign.PublicKey, error) {
	files := []struct{ name, text string }{
		{"niko-desktop-update.pub", primaryPub},
		{"niko-desktop-backup.pub", backupPub},
	}
	out := make([]minisign.PublicKey, 0, len(files))
	for _, f := range files {
		parsed, err := minisign.ParsePublicKey(f.text)
		if err != nil {
			return nil, fmt.Errorf("nikoupdater: %s: %w", f.name, err)
		}
		out = append(out, parsed)
	}
	return out, nil
}
