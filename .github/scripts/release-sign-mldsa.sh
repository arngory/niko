#!/bin/bash
# The second signature of SHA256SUMS, ML-DSA-65 beside minisign's (hybrid-sig-v1 §4, docs/design/hybrid-sig-client.md
# §5), after release-sign.sh: release.yml, jobs sign and publish, and ci.yml, job sign-check, with throwaway keys.
#
#   release-sign-mldsa.sh sign DIR     DIR/SHA256SUMS.<key ID>.mldsa65, the file the app asks for by its pinned key's ID
#   release-sign-mldsa.sh verify DIR   that file is there, alone, under the pinned key's ID, and both signatures hold
#
# Environment:
#   SIGTOOL        build-sigtool.sh's program
#   UPDATE_PUB     the minisign public key the app pins (niko-update.pub)
#   MLDSA_PUB      the ML-DSA-65 one paired with it (niko-update.mldsa65.pub), the file buildSrc puts into the app
#   MLDSA_SEED_FILE  (sign) the seed, the file sigtool keygen wrote
set -euo pipefail
step=$1 dir=$2
: "${SIGTOOL:?}" "${UPDATE_PUB:?}" "${MLDSA_PUB:?}"
# no «no key, no check»: an app that pins a key would take a release without the file for one of before it
[ -f "$MLDSA_PUB" ] || { echo "::error::$MLDSA_PUB is not there: nothing says which ML-DSA-65 key the app pins"; exit 1; }

# the ID in the file's second line; the signature is over it too, and sigtool has checked it is the key's
key_id() {
  local id
  id=$(sed -n '2s/^key: //p' "$1")
  [[ "$id" =~ ^[0-9a-f]{16}$ ]] || { echo "::error::$1 names no key ID" >&2; exit 1; }
  printf '%s' "$id"
}
check() { "$SIGTOOL" verify -minisign-pub "$UPDATE_PUB" -pub "$MLDSA_PUB" -require -mldsa65 "$1" "$dir/SHA256SUMS"; }

case "$step" in
  sign)
    : "${MLDSA_SEED_FILE:?}"
    rm -f "$dir"/SHA256SUMS*.mldsa65
    "$SIGTOOL" sign -seed "$MLDSA_SEED_FILE" -o "$dir/SHA256SUMS.mldsa65" "$dir/SHA256SUMS"
    # against the pinned key, before the file has its name: another seed's signature goes no further
    check "$dir/SHA256SUMS.mldsa65" || { rm -f "$dir/SHA256SUMS.mldsa65"; echo "::error::the seed is not the one of $MLDSA_PUB"; exit 1; }
    id=$(key_id "$dir/SHA256SUMS.mldsa65")
    mv "$dir/SHA256SUMS.mldsa65" "$dir/SHA256SUMS.$id.mldsa65"
    ;;
  verify)
    shopt -s nullglob
    files=("$dir"/*.mldsa65)
    [ ${#files[@]} -eq 1 ] || { echo "::error::${#files[@]} ML-DSA-65 signatures in $dir, not one"; exit 1; }
    check "${files[0]}"
    id=$(key_id "${files[0]}")
    [ "$(basename "${files[0]}")" = "SHA256SUMS.$id.mldsa65" ] ||
      { echo "::error::$(basename "${files[0]}") is of key $id: the app would not find it"; exit 1; }
    ;;
  *) echo "usage: release-sign-mldsa.sh sign|verify DIR" >&2; exit 2 ;;
esac
