package nikoresolvers

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"libcore/gittags"
)

// Checker looks for a release newer than the one held. It decides nothing about when: the caller starts a check at
// most once a day, only when a list is needed and only through a running connection (spec §8.1).
type Checker struct {
	// Client makes every request. It is required, and it is the caller's to make one that dials through the running
	// connection: the package never dials, so from the user's network a check is not a request to GitHub.
	Client *http.Client
	// Keys is the table of epochs to keys; BuildKeys for a build's own.
	Keys Keys
	// Repository is the repository to read, Repository when empty; GitBase and RawBase point at another server, for
	// tests.
	Repository       string
	GitBase, RawBase string
}

// Outcome is what a check found.
type Outcome struct {
	// Release is the highest release above the held one whose manifest verifies and whose resolvers.json is the
	// manifest's; nil when there is none: nothing newer, or every one of the highest tags was refused (Alarms say
	// why). It is for the caller to install, its three files together and atomically.
	Release *Release
	// Alarms are lines for Niko's diagnostics: the false tag names, the tags only counted, and each tag whose files
	// were refused, with the reason. An alarm never takes away the list the client holds or the embedded one.
	Alarms []string
	// Events are the alarms that say a published release is not what it was: a manifest of the held version that is
	// not the held one ("one version, one manifest", spec §3.3). They are in Alarms as well.
	Events []string
	// Protocol is the git protocol the tags came by: 2 or 0.
	Protocol int
}

// Check lists the tags of every epoch the keys have that is not below the held one; of the canonical tags above the
// held version, takes the 4 highest (MaxManifestsPerCheck), and for each, highest first, fetches its manifest by the
// commit's SHA, the signature file of each key of its epoch and, once the manifest verifies, resolvers.json; the first
// that verifies in full is the release. A tag whose files do not (a false name, a bad signature, a mismatch) is an
// alarm and never hides the next one. An error is a check that did not complete: the list of tags was not whole, a
// request failed, GitHub's limits (gittags.ErrLimited); the Outcome beside it still has the alarms so far.
//
// A tag at the held version is looked at too, for its manifest alone: if its SHA-256 is not the held one's
// (Held.ManifestSHA256, when known) it is an Event. That one request is not one of the four.
func (c Checker) Check(ctx context.Context, held Held) (Outcome, error) {
	var out Outcome
	epochs := c.Keys.Epochs(held.Epoch)
	if len(epochs) == 0 {
		return out, fmt.Errorf("%w: the keys have none at or above epoch %d", ErrEpoch, held.Epoch)
	}
	source := gittags.Source{
		Client: c.Client, Repository: orDefault(c.Repository, Repository), GitBase: c.GitBase, RawBase: c.RawBase,
	}
	// the tags at the held version are asked for as well, for the event
	floor := gittags.Version{Epoch: held.Epoch, N: held.Version}
	if held.Version > 0 && held.ManifestSHA256 != "" {
		floor.N--
	}
	listed, err := source.List(ctx, gittags.Query{Prefix: TagPrefix, Epochs: epochs, Held: floor})
	if err != nil {
		return out, fmt.Errorf("the tags of %s: %w", source.Repository, err)
	}
	out.Alarms, out.Protocol = listed.Alarms, listed.Protocol

	var candidates []gittags.Tag
	for _, tag := range listed.Tags {
		switch {
		case held.above(tag.Epoch, tag.N):
			candidates = append(candidates, tag)
		case tag.Epoch == held.Epoch && tag.N == held.Version && held.ManifestSHA256 != "":
			c.checkHeld(ctx, source, tag, held, &out)
		}
	}
	if len(candidates) > MaxManifestsPerCheck {
		candidates = candidates[:MaxManifestsPerCheck]
	}
	for _, tag := range candidates {
		release, err := c.fetch(ctx, source, tag)
		if err != nil {
			if refused(err) {
				out.Alarms = append(out.Alarms, fmt.Sprintf("%s: %v", tag.Name, err))
				continue
			}
			return out, fmt.Errorf("%s: %w", tag.Name, err)
		}
		if err := held.Supersedes(release.Epoch, release.Version, release.ManifestSHA256); err != nil {
			out.Alarms = append(out.Alarms, fmt.Sprintf("%s: %v", tag.Name, err))
			continue
		}
		out.Release = release
		return out, nil
	}
	return out, nil
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// refused says whether err is the files of a tag being not what a release is (the tag is false: an alarm), and not a
// request failing (the check did not complete). A file missing at the commit is the first: a tag with no release in
// it is no release.
func refused(err error) bool {
	if errors.Is(err, gittags.ErrLimited) || errors.Is(err, gittags.ErrUnavailable) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	for _, kind := range []error{ErrFormat, ErrTooLarge, ErrEpoch, ErrTagMismatch, ErrSignature, ErrTrustedComment,
		ErrFileSize, ErrFileHash, ErrRollback, ErrOtherManifest, gittags.ErrNotFound} {
		if errors.Is(err, kind) {
			return true
		}
	}
	return false
}

// fetch is the release at the tag's commit: manifest.json and the signature file of each key of the epoch (a key's
// file that is not there is that key not signing), then, once they verify, resolvers.json at the size the manifest
// says.
func (c Checker) fetch(ctx context.Context, source gittags.Source, tag gittags.Tag) (*Release, error) {
	manifest, err := source.Raw(ctx, tag.Commit, ManifestName, MaxManifestSize)
	if err != nil {
		return nil, fmt.Errorf("manifest.json: %w", err)
	}
	var verified *Release
	var manifestOf *Manifest
	var refusal error
	for _, key := range c.Keys[tag.Epoch] {
		signature, err := source.Raw(ctx, tag.Commit, SignatureName(key), MaxSignatureSize)
		if errors.Is(err, gittags.ErrNotFound) {
			refusal = fmt.Errorf("%w: no %s", ErrSignature, SignatureName(key))
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", SignatureName(key), err)
		}
		if verified, manifestOf, err = VerifyManifest(c.Keys, tag.Name, manifest, signature); err == nil {
			break
		}
		refusal = err
	}
	if verified == nil {
		if refusal == nil {
			refusal = fmt.Errorf("%w: no key", ErrSignature)
		}
		return nil, refusal
	}
	resolvers, err := source.Raw(ctx, tag.Commit, ResolversName, int64(manifestOf.Resolvers.Size))
	if err != nil {
		return nil, fmt.Errorf("resolvers.json: %w", err)
	}
	if err := VerifyResolvers(manifestOf, resolvers, verified); err != nil {
		return nil, err
	}
	verified.Commit = tag.Commit
	return verified, nil
}

// checkHeld looks at the manifest of the tag at the held version: one version, one manifest. A manifest that is not
// the held one is an event; a request that fails is not (the held list stays, the next check looks again).
func (c Checker) checkHeld(ctx context.Context, source gittags.Source, tag gittags.Tag, held Held, out *Outcome) {
	manifest, err := source.Raw(ctx, tag.Commit, ManifestName, MaxManifestSize)
	if err != nil {
		out.Alarms = append(out.Alarms, fmt.Sprintf("%s: the held version's manifest not read: %v", tag.Name, err))
		return
	}
	if sum := SHA256Hex(manifest); sum != held.ManifestSHA256 {
		event := fmt.Sprintf("%s: %v", tag.Name, held.Supersedes(tag.Epoch, tag.N, sum))
		out.Events = append(out.Events, event)
		out.Alarms = append(out.Alarms, event)
	}
}
