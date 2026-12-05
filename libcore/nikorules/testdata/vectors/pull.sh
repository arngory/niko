#!/bin/sh
# Copies the signed test vectors of arngory/niko-routes (its testdata/vectors/, docs/FORMAT.md §10) as of one commit:
# the public keys and expected/, the bytes a reader fetches. Not input/ (the builder's) and not the *.key secret
# halves (throwaway, but no private key is carried here). It writes README.md with the commit it took.
#
#   libcore/nikorules/testdata/vectors/pull.sh <commit> [<a clone of arngory/niko-routes>]
#
# Without a clone it makes one with gh in a temporary directory. Nothing here is edited by hand: to take a newer
# vector, run this again with its commit and commit what changed.
set -eu
[ $# -ge 1 ] || { echo "usage: $0 <commit> [<a clone of arngory/niko-routes>]" >&2; exit 2; }
here=$(cd "$(dirname "$0")" && pwd)
src=${2:-}
if [ -z "$src" ]; then
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    gh repo clone arngory/niko-routes "$tmp/niko-routes" -- --quiet
    src=$tmp/niko-routes
fi
commit=$(git -C "$src" rev-parse --verify "$1^{commit}")
vectors=$(git -C "$src" ls-tree --name-only "$commit" testdata/vectors/ | sed 's|.*/||')
for name in $vectors; do
    rm -rf "${here:?}/$name"
    mkdir -p "$here/$name"
    git -C "$src" archive "$commit" "testdata/vectors/$name/keys" "testdata/vectors/$name/expected" |
        tar -x -C "$here/$name" --strip-components=3 --exclude='*.key'
done
cat > "$here/README.md" <<README
The signed test vectors of arngory/niko-routes (\`testdata/vectors/\`, its \`docs/FORMAT.md\` §10), as of its commit

    $commit

The public keys and \`expected/\`, the bytes a reader fetches. The keys are throwaway, TEST ONLY, of epoch 0, which
no build trusts; their secret halves are not copied.

Copied by \`pull.sh\`, never edited by hand. To take a newer vector:

    libcore/nikorules/testdata/vectors/pull.sh <commit>
README
echo "vectors of $commit: $(echo $vectors)"
