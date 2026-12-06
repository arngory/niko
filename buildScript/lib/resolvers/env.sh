# The resolver lists the build embeds (libcore/resolverlists/embedded, put there by buildScript/lib/resolvers.sh): the
# snapshot of arngory/niko-resolvers (docs/RELEASES.md there, §8.1), the floor under every list the app downloads
# later (§3.3). One release, held by its tag and by the SHA-256 of its manifest.json.
#
# r1.1 (built 2026-12-06): six resolvers, each address named OK by a measurement. Global: Cloudflare, Google, Quad9;
# national for ru: MSK-IX, NSDI, Yandex. To drop the snapshot, empty both lines; the hardcoded lists of each country
# then answer until the app has downloaded one.
#
# A newer release: take its tag (r<epoch>.<version>) and the SHA-256 of the manifest.json at that tag's commit
# (https://raw.githubusercontent.com/arngory/niko-resolvers/<commit>/manifest.json), and change the two lines below
# together, in a pull request of its own (CONTRIBUTING.md, "Pins"). resolvers.sh fetches the release with the app's own
# reader, which verifies its signature against the key embedded in libcore/nikoresolvers/keys, and refuses a manifest
# that is not the pinned one.
export RESOLVERS_TAG="r1.1"
export RESOLVERS_MANIFEST_SHA256="62ef55d17d2582cb3a6bb176299f53791cd98dc034561e61566e70566e31e768"
