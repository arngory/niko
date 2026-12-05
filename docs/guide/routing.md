# Routing in Niko

English | [Русский](routing.ru.md)

A route rule sends the connections it matches to an outbound: **Proxy** (the selected profile), **Bypass** (directly,
past the proxy), **Block**, or another profile of your list. The rules are checked from the top of the list down;
the first one that matches decides, and a connection no rule matches goes through the proxy.

What a rule can match (all of the fields you fill must match):

- **Apps** — the apps whose connections it takes (VPN mode only).
- **Domain** — one per line: `example.com` (with its subdomains), `full:`, `keyword:`, `regexp:`, `geosite:ru`, or a
  remote rule-set `rule-set:https://…/geosite-ru.srs`. A domain is known when the app asked for it by name (DNS,
  the TLS or HTTP name of the connection).
- **IP** — `1.2.3.0/24`, `geoip:ru`, `geoip:private`, or a remote rule-set `rule-set:https://…/geoip-ru.srs`.
- **Port**, **source**, **source port**, **network** (tcp, udp) and **protocol** (tls, http, quic, dns, bittorrent…,
  as the core recognises it from the first bytes).

Things worth knowing before you add rules:

- A rule that bypasses the proxy for a wide range (all of `geoip:ru`, say) shows your real address to those sites.
- **Block** on DNS or on the proxy's own server breaks the connection altogether: keep the defaults until a rule is
  needed.
- **Preset: Russia** adds two ready rules: what is blocked in Russia goes through the proxy, Russian services directly.
  Rules above it come first; its lists update by themselves.
- A raycontrol node's own rows, its DNS and the local network of your devices are routed by the app itself, above
  your rules.
- A port knock on a server of your own (`knock`, `nc -z`) through the proxy arrives from the proxy server's address,
  not yours, and a server that opens a port for the address that knocked opens it for the wrong one. Add a
  **Bypass** rule for that host.
- With **Honest connect** on (Settings → Experiments) an app's connection opens only when the destination answered,
  so a closed port or a dead host is the app's own error. For that the first bytes of a TCP connection are read only
  on ports 80 and 443: a **Domain** rule does not take a connection an app made by address to another port, and DNS
  over TCP is caught on port 53 alone. A rule of yours with a **protocol** of TCP (tls, http, dns, bittorrent, ssh,
  rdp) brings the reading back for every port, and with it the immediate «connected».
