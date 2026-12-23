// Command resolversembed puts the build's snapshot of the resolver lists into libcore/resolverlists/embedded: the
// release the pin names (buildScript/lib/resolvers/env.sh), fetched by libcore/nikoresolvers' own reader, which
// verifies its signature, its files' sizes and hashes and its manifest's tag (spec §3.4), and held to the pin's SHA-256
// of manifest.json. A build step, run by buildScript/lib/resolvers.sh, and the one place this code dials: from the
// build machine, never from a user's device.
//
//	resolversembed -dir DIR [-tag r1.12 -sha256 HEX]
//
// With no -tag (no pin: no release is out yet, or the pin is cleared) the directory is emptied of a snapshot and the
// build has none; the command asks no server and fails nothing, so a build offline is as good as before. With a tag, a
// release that is not that tag's, or whose manifest is not the pinned one, is an error and nothing is written.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"libcore/nikoresolvers"
	"libcore/nikosig"
	"libcore/resolverlists"
)

func main() {
	dir := flag.String("dir", "", "the directory of the snapshot (libcore/resolverlists/embedded)")
	tag := flag.String("tag", "", "the pinned release's tag, empty for no snapshot")
	sum := flag.String("sha256", "", "the pinned SHA-256 of the release's manifest.json")
	flag.Parse()
	if *dir == "" {
		fmt.Fprintln(os.Stderr, "resolversembed: -dir is required")
		os.Exit(2)
	}
	if err := run(context.Background(), *dir, *tag, *sum, nikoresolvers.Checker{}); err != nil {
		fmt.Fprintln(os.Stderr, "resolversembed:", err)
		os.Exit(1)
	}
}

// The files of a snapshot that run writes and clears; anything else in the directory (its .gitkeep) stays.
var generated = []string{resolverlists.TagFile, nikoresolvers.ManifestName, nikoresolvers.ResolversName, "manifest.json.*.minisig", "manifest.json.*" + nikosig.Extension}

func run(ctx context.Context, dir, tag, sum string, checker nikoresolvers.Checker) error {
	if err := clear(dir); err != nil {
		return err
	}
	if tag == "" {
		if sum != "" {
			return fmt.Errorf("a SHA-256 is pinned with no tag")
		}
		fmt.Println("resolversembed: no pin, no snapshot")
		return nil
	}
	if len(sum) != 64 {
		return fmt.Errorf("the pin of %s has no SHA-256 of its manifest.json", tag)
	}
	keys, err := nikoresolvers.BuildKeys()
	if err != nil {
		return err
	}
	if checker.Keys == nil {
		checker.Keys = keys
	}
	if checker.Client == nil {
		checker.Client = &http.Client{Timeout: 2 * time.Minute}
	}
	release, err := checker.Fetch(ctx, tag)
	if err != nil {
		return fmt.Errorf("%s: %w", tag, err)
	}
	if release.ManifestSHA256 != sum {
		return fmt.Errorf("%s: the manifest is %s, the pin is %s", tag, release.ManifestSHA256, sum)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	signature := nikoresolvers.ManifestName + "." + release.KeyID + ".minisig"
	files := map[string][]byte{
		resolverlists.TagFile:       []byte(release.Tag),
		nikoresolvers.ManifestName:  release.ManifestJSON,
		nikoresolvers.ResolversName: release.ResolversJSON,
		signature:                   release.Signature,
	}
	if release.MLDSA != nil {
		files[nikoresolvers.ManifestName+"."+release.MLDSAKeyID+nikosig.Extension] = release.MLDSA
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return err
		}
	}
	// what was written reads back as the build will read it
	back, err := resolverlists.ReadSnapshot(os.DirFS(dir), checker.Keys)
	if err != nil {
		_ = clear(dir)
		return err
	}
	fmt.Printf("resolversembed: %s, version %d, built %d, manifest %s\n", back.Tag, back.Version, back.Built, back.ManifestSHA256)
	return nil
}

func clear(dir string) error {
	for _, pattern := range generated {
		matches, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			return err
		}
		for _, name := range matches {
			if err := os.Remove(name); err != nil {
				return err
			}
		}
	}
	return nil
}
