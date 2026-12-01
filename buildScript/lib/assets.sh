#!/bin/bash

set -e

DIR=app/src/main/assets/sing-box
rm -rf $DIR
mkdir -p $DIR
cd $DIR

# the latest release tag of a GitHub repository; with GITHUB_TOKEN set (CI) the call is authenticated, since
# the unauthenticated rate limit is shared by the runners' addresses. An empty answer stops the build here.
# --retry-all-errors: GitHub sometimes answers with a status --retry alone does not repeat (618). The answer goes to
# a file, not a pipe: a retry starts the file anew, a pipe would get the failed attempt's bytes too
get_latest_release() {
  local answer tag
  answer=$(mktemp)
  curl -fsS --retry 3 --retry-all-errors --retry-delay 2 ${GITHUB_TOKEN:+-H "Authorization: Bearer $GITHUB_TOKEN"} \
    -o "$answer" "https://api.github.com/repos/$1/releases/latest" || true
  tag=$(grep '"tag_name":' "$answer" |
    sed -E 's/.*"([^"]+)".*/\1/')
  rm -f "$answer"
  if [ -z "$tag" ]; then
    echo "no latest release of $1 (GitHub API rate limit or no network?)" >&2
    exit 1
  fi
  echo "$tag"
}

####
VERSION_GEOIP=`get_latest_release "SagerNet/sing-geoip"`
echo VERSION_GEOIP=$VERSION_GEOIP
echo -n $VERSION_GEOIP > geoip.version.txt
curl -fLSsO --retry 3 --retry-all-errors --retry-delay 2 https://github.com/SagerNet/sing-geoip/releases/download/$VERSION_GEOIP/geoip.db
xz -9 geoip.db

####
VERSION_GEOSITE=`get_latest_release "SagerNet/sing-geosite"`
echo VERSION_GEOSITE=$VERSION_GEOSITE
echo -n $VERSION_GEOSITE > geosite.version.txt
curl -fLSsO --retry 3 --retry-all-errors --retry-delay 2 https://github.com/SagerNet/sing-geosite/releases/download/$VERSION_GEOSITE/geosite.db
xz -9 geosite.db
