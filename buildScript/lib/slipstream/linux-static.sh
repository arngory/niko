#!/bin/sh
# Inside the Alpine container of linux.sh: slipstream-client from the sources at /src (read-only), static (musl,
# OpenSSL linked in, no library of the system's at run time), into /out. As the fork's server-static.sh builds its
# server; the least packet is the server's (64, server-v0.3.0), as in the Android build (build.sh).
set -eu
apk add --no-cache build-base cmake ninja meson pkgconf git linux-headers perl curl > /dev/null
# OpenSSL pinned, built from its release as the fork's android-openssl.sh does (Alpine's openssl-dev follows the
# branch and drops its old -rN): the SHA-256 is the one openssl.org publishes (openssl-$version.tar.gz.sha256),
# and the release's PGP signature checks with its signing key B146 647E 45A7 B339 47AB 226B 2A2C 87D1 6169 2D40
openssl_version=3.5.10
openssl_sha256=809c73022dfbda5dc7c6c6908cb838d59cbbace61c02f4e6b5cbf0b3c456ca03
openssl=/tmp/openssl
curl -fsSL --retry 3 -o /tmp/openssl.tar.gz \
  "https://github.com/openssl/openssl/releases/download/openssl-$openssl_version/openssl-$openssl_version.tar.gz"
echo "$openssl_sha256  /tmp/openssl.tar.gz" | sha256sum -c - > /dev/null
tar -xzf /tmp/openssl.tar.gz -C /tmp
(
  cd "/tmp/openssl-$openssl_version"
  ./Configure no-shared no-tests no-engine no-zlib --prefix="$openssl" --libdir=lib > /tmp/openssl.log 2>&1
  make -j"$(nproc)" build_libs >> /tmp/openssl.log 2>&1
  make install_dev >> /tmp/openssl.log 2>&1
) || { tail -n 80 /tmp/openssl.log; exit 1; }
# picoquic's CMake asks git for its version; the sources are another user's
git config --global --add safe.directory '*'
build=/tmp/slipstream-build
# c_args: the client's sources name glibc's own (pthread_setname_np) and take signal.h as it comes with glibc's other
# headers; musl gives both when asked
OPENSSL_ROOT_DIR=$openssl PKG_CONFIG_PATH=$openssl/lib/pkgconfig \
  meson setup --buildtype=release --warnlevel=0 -Db_lto=false -Ddefault_library=static -Dprefer_static=true \
  -Dstatic_openssl=true -Denforced_initial_mtu=64 -Dc_args='-D_GNU_SOURCE -include signal.h' -Dc_link_args=-static \
  -Dcpp_link_args='-static -static-libstdc++ -static-libgcc' "$build" /src > "$build.log" 2>&1 ||
  { cat "$build.log"; exit 1; }
# picoquic's own CMake cache, among those of what it builds with
cache=$(find "$build" -name CMakeCache.txt -exec grep -l '^PICOQUIC_ENFORCED_INITIAL_MTU:' {} + | head -n 1)
grep -qx 'PICOQUIC_ENFORCED_INITIAL_MTU:STRING=64' "${cache:-/dev/null}" || {
  echo "slipstream: PICOQUIC_ENFORCED_INITIAL_MTU is not 64 in ${cache:-any CMakeCache.txt under $build}" >&2
  exit 1
}
grep -qx "OPENSSL_CRYPTO_LIBRARY:FILEPATH=$openssl/lib/libcrypto.a" "$cache" || {
  echo "slipstream: picoquic does not take the OpenSSL of $openssl:" >&2
  grep '^OPENSSL_' "$cache" >&2
  exit 1
}
ninja -C "$build" slipstream-client > "$build.log" 2>&1 || { tail -n 80 "$build.log"; exit 1; }
client="$build/slipstream-client"
if ldd "$client" 2>&1 | grep -q '=>'; then
  echo "slipstream-client is not static:" >&2
  ldd "$client" >&2
  exit 1
fi
strings "$client" | grep -q "^OpenSSL $openssl_version " || { echo "slipstream-client has no OpenSSL $openssl_version" >&2; exit 1; }
strip "$client"
# it runs, and knows the options nikod gives it
"$client" --help > "$build.help" 2>&1 || true
for option in tcp-listen-host tcp-listen-port domain resolver pin alpn sni dnsauth clock-offset quiet; do
  grep -q -- "--$option" "$build.help" || { echo "slipstream-client has no --$option:" >&2; cat "$build.help" >&2; exit 1; }
done
install -m 755 "$client" /out/slipstream-client
chown "${OWNER:-0:0}" /out/slipstream-client
