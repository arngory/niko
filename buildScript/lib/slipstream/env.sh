# The bundled slipstream client (raycontrol slipstream-v1): arngory/slipstream at this commit, its own Android build.
# 4907355 (branch niko, the fork's lasting client line): the client takes the node's domain, pin, ALPN and SNI from
# SLIPSTREAM_DOMAIN, SLIPSTREAM_PIN, SLIPSTREAM_ALPN and SLIPSTREAM_SNI too (an argument wins), so they need not be in
# its command line, which any local user reads. On 3e210fd (arngory/slipstream#13): picoquic 3ef4bd7
# (arngory/picoquic#3), lost Initial packets repeated before the whole ClientHello is sent; before it 893e260
# (arngory/slipstream#9: X25519 alone in the handshake).
export REPOSITORY_SLIPSTREAM="https://github.com/arngory/slipstream.git"
export COMMIT_SLIPSTREAM="4907355d21e9ab7025055618163941fa654eee7e"
