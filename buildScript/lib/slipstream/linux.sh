#!/usr/bin/env bash
# The slipstream client for a computer under Linux, which nikod runs beside the core (libcore/nikoservice's
# slipstream.go): arngory/slipstream at COMMIT_SLIPSTREAM (env.sh: the commit the Android client is built from), with
# PICOQUIC_ENFORCED_INITIAL_MTU=64 as there, static (Alpine, musl, OpenSSL linked in): one file that runs on any Linux
# of its architecture, as nikod itself does. Built in a container of the Alpine release pinned here, as the fork
# builds its server (its .github/scripts/server-static.sh); linux-static.sh is what runs inside.
#
#   buildScript/lib/slipstream/linux.sh [OUTPUT]
#
# OUTPUT: the file to write (default: slipstream-client in the current directory), for the machine's own
# architecture; it goes beside nikod under that name. From any directory, and from another repository's CI
# (arngory/niko-desktop builds nikod from this repository at the commit it pins): it takes nothing of this tree but
# its own directory, and needs git and docker. SLIPSTREAM_WORK: where the sources go (default: a temporary directory,
# removed after).
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=buildScript/lib/slipstream/env.sh
source "$here/env.sh"
# Alpine 3.24.4, the image of every architecture by its digest
alpine="alpine@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf"

output=${1:-slipstream-client}
mkdir -p "$(dirname "$output")"
output="$(cd "$(dirname "$output")" && pwd)/$(basename "$output")"
work=${SLIPSTREAM_WORK:-}
if [ -z "$work" ]; then
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
fi
src="$work/slipstream"
out="$work/out"
mkdir -p "$out"
if [ ! -d "$src/.git" ]; then
  git init -q "$src"
  git -C "$src" remote add origin "$REPOSITORY_SLIPSTREAM"
fi
git -C "$src" fetch -q --depth 1 origin "$COMMIT_SLIPSTREAM"
git -C "$src" checkout -q --force "$COMMIT_SLIPSTREAM"
git -C "$src" submodule update -q --init --recursive
[ "$(git -C "$src" rev-parse HEAD)" = "$COMMIT_SLIPSTREAM" ]

# the sources read-only, the build inside the container; what it writes is the caller's (OWNER)
docker run --rm -e OWNER="$(id -u):$(id -g)" -v "$src":/src:ro -v "$here/linux-static.sh":/linux-static.sh:ro \
  -v "$out":/out "$alpine" sh /linux-static.sh
install -m 755 "$out/slipstream-client" "$output"
ls -l "$output"
sha256sum "$output"
