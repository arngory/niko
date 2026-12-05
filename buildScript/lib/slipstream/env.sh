# The bundled slipstream client (raycontrol slipstream-v1): arngory/slipstream at this commit, its own Android build.
# 5740b6e (arngory/slipstream#5, branch client/pin-alpn-sni): picoquic b767878, upstream's tag v2026.12.04.27cd40d
# merged into arngory/picoquic's slipstream line; the wire is as it was (enforced MTU 64), and it runs against
# server-v0.3.0 as against the server of the same picoquic. Before it 6619b3b.
export REPOSITORY_SLIPSTREAM="https://github.com/arngory/slipstream.git"
export COMMIT_SLIPSTREAM="5740b6e443285ae042522c92fe120bfd508060a9"
