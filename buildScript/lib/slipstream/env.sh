# The bundled slipstream client (raycontrol slipstream-v1): arngory/slipstream at this commit, its own Android build.
# 3e210fd (arngory/slipstream#13, branch client/pin-alpn-sni): picoquic 3ef4bd7 (arngory/picoquic#3), the client
# repeats lost Initial packets before its whole ClientHello is sent; with the first 10 queries lost at a long zone it
# hung for 30 s. Before it 893e260 (arngory/slipstream#9: X25519 alone in the handshake).
export REPOSITORY_SLIPSTREAM="https://github.com/arngory/slipstream.git"
export COMMIT_SLIPSTREAM="3e210fdbb805ef67a1bde9ba6d15c5d5077b66c8"
