# The resolver lists the build embeds (libcore/resolverlists/embedded, put there by buildScript/lib/resolvers.sh): the
# snapshot of arngory/niko-resolvers (docs/RELEASES.md there, §8.1), the floor under every list the app downloads
# later (§3.3). One release, held by its tag and by the SHA-256 of its manifest.json.
#
# No release is out yet, so the pin is empty and the build has no snapshot: the hardcoded lists of each country answer
# until the app has downloaded one, and a build offline is as good as before. The pin first moves when a release is
# not empty (§8.1: an empty release would change nothing).
#
# A newer release: take its tag (r<epoch>.<version>) and the SHA-256 of the manifest.json at that tag's commit
# (https://raw.githubusercontent.com/arngory/niko-resolvers/<commit>/manifest.json), and change the two lines below
# together, in a pull request of its own (CONTRIBUTING.md, "Pins"). resolvers.sh fetches the release with the app's own
# reader, which verifies its signature against the key embedded in libcore/nikoresolvers/keys, and refuses a manifest
# that is not the pinned one. To drop the snapshot, empty both.
export RESOLVERS_TAG=""
export RESOLVERS_MANIFEST_SHA256=""
