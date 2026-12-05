#!/bin/sh
# Inside the Alpine container of linux.sh: slipstream-client from the sources at /src (read-only), static (musl,
# OpenSSL linked in, no library of the system's at run time), into /out. As the fork's server-static.sh builds its
# server; the least packet is the server's (64, server-v0.3.0), as in the Android build (build.sh).
set -eu
apk add --no-cache build-base cmake ninja meson pkgconf git linux-headers openssl-dev openssl-libs-static > /dev/null
# picoquic's CMake asks git for its version; the sources are another user's
git config --global --add safe.directory '*'
build=/tmp/slipstream-build
# c_args: the client's sources name glibc's own (pthread_setname_np) and take signal.h as it comes with glibc's other
# headers; musl gives both when asked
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
ninja -C "$build" slipstream-client > "$build.log" 2>&1 || { tail -n 80 "$build.log"; exit 1; }
client="$build/slipstream-client"
if ldd "$client" 2>&1 | grep -q '=>'; then
  echo "slipstream-client is not static:" >&2
  ldd "$client" >&2
  exit 1
fi
strip "$client"
# it runs, and knows the options nikod gives it
"$client" --help > "$build.help" 2>&1 || true
for option in tcp-listen-host tcp-listen-port domain resolver pin alpn sni dnsauth clock-offset quiet; do
  grep -q -- "--$option" "$build.help" || { echo "slipstream-client has no --$option:" >&2; cat "$build.help" >&2; exit 1; }
done
install -m 755 "$client" /out/slipstream-client
chown "${OWNER:-0:0}" /out/slipstream-client
