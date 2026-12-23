#!/bin/bash

set -e

# the pins: each database's release tag and the SHA-256 of its file
source buildScript/lib/assets_env.sh

SRC=$PWD/buildScript/lib/assets
DIR=app/src/main/assets/sing-box
rm -rf $DIR
mkdir -p $DIR
cd $DIR

# take_pinned TAG NAME SHA256: the repository's NAME.db.xz into this directory with its tag beside, only when what it
# unpacks to is the pinned file; any other stops the build, so it cannot reach the APK
take_pinned() {
  local actual
  actual=$(xz -dc "$SRC/$2.db.xz" | sha256sum | cut -d' ' -f1)
  if [ "$actual" != "$3" ]; then
    echo "$2.db.xz ($1): expected SHA-256 $3 (buildScript/lib/assets_env.sh), it unpacks to $actual" >&2
    exit 1
  fi
  cp "$SRC/$2.db.xz" .
  echo -n "$1" > "$2.version.txt"
}

echo VERSION_GEOIP=$GEOIP_TAG
take_pinned "$GEOIP_TAG" geoip "$GEOIP_SHA256"

echo VERSION_GEOSITE=$GEOSITE_TAG
take_pinned "$GEOSITE_TAG" geosite "$GEOSITE_SHA256"
