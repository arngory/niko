# The bundled slipstream client (raycontrol slipstream-v1): arngory/slipstream at this commit, its own Android build.
# 893e260 (arngory/slipstream#9, branch client/pin-alpn-sni): the client offers X25519 alone in the QUIC handshake;
# linked with OpenSSL 3.5 picoquic put the hybrid X25519MLKEM768 first, a 1434-byte ClientHello that server-v0.3.1
# (OpenSSL 3.3.7) answers with a HelloRetryRequest. Before it 5740b6e (picoquic b767878, upstream v2026.12.04).
export REPOSITORY_SLIPSTREAM="https://github.com/arngory/slipstream.git"
export COMMIT_SLIPSTREAM="893e260b5af42df9a30b5bae2211bfe1a7a86ce1"
