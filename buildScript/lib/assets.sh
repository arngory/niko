#!/bin/bash

set -e

# the pins: each database's release tag and the SHA-256 of its file
source buildScript/lib/assets_env.sh

DIR=app/src/main/assets/sing-box
rm -rf $DIR
mkdir -p $DIR
cd $DIR

# fetch_pinned RELEASES TAG FILE SHA256: that release's file into this directory, kept only when its SHA-256 is the
# pinned one; any other file stops the build and is removed, so it cannot reach the APK.
# --retry-all-errors: GitHub sometimes answers with a status --retry alone does not repeat (618)
fetch_pinned() {
  local actual
  curl -fLSs --retry 3 --retry-all-errors --retry-delay 2 -o "$3" "$1/download/$2/$3"
  actual=$(sha256sum "$3" | cut -d' ' -f1)
  if [ "$actual" != "$4" ]; then
    rm -f "$3"
    echo "$3 of $1/tag/$2: expected SHA-256 $4 (buildScript/lib/assets_env.sh), the download has $actual" >&2
    exit 1
  fi
}

####
echo VERSION_GEOIP=$GEOIP_TAG
fetch_pinned "$GEOIP_RELEASES" "$GEOIP_TAG" geoip.db "$GEOIP_SHA256"
echo -n $GEOIP_TAG > geoip.version.txt
xz -9 geoip.db

####
echo VERSION_GEOSITE=$GEOSITE_TAG
fetch_pinned "$GEOSITE_RELEASES" "$GEOSITE_TAG" geosite.db "$GEOSITE_SHA256"
echo -n $GEOSITE_TAG > geosite.version.txt
xz -9 geosite.db
