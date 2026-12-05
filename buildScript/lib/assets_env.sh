# The rule databases the APK carries (assets/sing-box/geoip.db.xz and geosite.db.xz, put there by
# buildScript/lib/assets.sh): SagerNet's releases, each held by its tag and by the SHA-256 of its file. The tag is
# also the version the app shows and compares with the copy on the device (libcore/assets_android.go: the APK's
# database replaces an older one), so it stays the release's number as it is.
# geoip 20261112 and geosite 20261205032744: the latest releases on 2026-12-05. Each SHA-256 is computed from the
# downloaded file and is the one the release's own geoip.db.sha256sum / geosite.db.sha256sum holds.
# A newer release: download the .db of its tag ($GEOIP_RELEASES/download/<tag>/geoip.db, the same for geosite), take
# its `sha256sum`, compare it with the release's .sha256sum file, and change the tag and the hash here together, in
# a pull request of its own (CONTRIBUTING.md, "Pins"). assets.sh refuses a file whose hash is not the one here.
export GEOIP_RELEASES="https://github.com/SagerNet/sing-geoip/releases"
export GEOIP_TAG="20261112"
export GEOIP_SHA256="0da32148f688ba65c0c6b2e2e0b1e6261802534819545d6fd2e3c8e71322825e"
export GEOSITE_RELEASES="https://github.com/SagerNet/sing-geosite/releases"
export GEOSITE_TAG="20261205032744"
export GEOSITE_SHA256="f2304a86b52987833fe999b45db0e531d9e16400194d4c31e8a1c7ec9fb396f5"
