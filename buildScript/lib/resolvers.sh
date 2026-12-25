#!/bin/bash
# The build's snapshot of the resolver lists, from the pin (buildScript/lib/resolvers/env.sh), into
# libcore/resolverlists/embedded. Run at the repository's root, before libcore is built.
#   - no pin: the snapshot directory is emptied and nothing is fetched (no network, no Go needed);
#   - a pin: libcore/cmd/resolversembed fetches that release, verifies it as the app does and checks the pinned hash;
#     any other release stops the build.
set -euo pipefail

# shellcheck source=buildScript/lib/resolvers/env.sh
source buildScript/lib/resolvers/env.sh

DIR="$PWD/libcore/resolverlists/embedded"
if [ -z "$RESOLVERS_TAG" ] && [ -z "$RESOLVERS_MANIFEST_SHA256" ]; then
  mkdir -p "$DIR"
  rm -f "$DIR/tag" "$DIR/manifest.json" "$DIR/resolvers.json" "$DIR"/manifest.json.*.minisig "$DIR"/manifest.json.*.mldsa65
  echo "no resolver lists pinned: the build has no snapshot"
  exit 0
fi
# GitHub answers 503 now and then: a few tries before the build stops
for wait in 5 15 45 0; do
  (cd libcore && go run ./cmd/resolversembed -dir "$DIR" -tag "$RESOLVERS_TAG" -sha256 "$RESOLVERS_MANIFEST_SHA256") && exit 0
  [ "$wait" = 0 ] || { echo "resolver lists: again in $wait s"; sleep "$wait"; }
done
exit 1
