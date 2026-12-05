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
  Rules above it come first; its lists are downloaded once you connect and update by themselves.
- The lists of rules (`srs:https://…`, `rule-set:https://…`) are downloaded only through the running connection, by
  your rules (a list's host that no rule names goes through the proxy), never from your own address around it: with
  Niko off they wait until you connect.
- A remote rule-set (`rule-set:https://…`) is downloaded by the app itself, checked and updated by the rule-set update
  interval of the settings. Until it is downloaded (the first start with it) the
  core fetches it for the rule as before. Its names are resolved by the rule's DNS (**Bypass**: your network's
  resolver) only when the app has read the set and each of its rules with subnets has domains too: a set that keeps
  its subnets in a rule of their own would send every name the device asks there, so the rule matches by such a set
  without its DNS. A rule-set over plain `http://` is not downloaded by the app; the core fetches it, and it is in no
  DNS rule.
- A raycontrol node's own rows, its DNS and the local network of your devices are routed by the app itself, above
  your rules.
