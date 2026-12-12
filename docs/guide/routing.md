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
  your rules (a list's host that no rule names goes through the proxy), never from your own address around it: with Niko
  off they wait until you connect. On the phone in VPN mode with **Local network directly** a list at an address of the
  local network (`https://192.168.…`) goes directly, as apps reach it.
- A remote rule-set (`rule-set:https://…`) is downloaded by the app itself, checked and updated by the rule-set update
  interval of the settings. Until it is downloaded (the first start with it) the
  core fetches it for the rule as before. Its names are resolved by the rule's DNS (**Bypass**: your network's
  resolver) only when the app has read the set and each of its rules with subnets has domains too: a set that keeps
  its subnets in a rule of their own would send every name the device asks there, so the rule matches by such a set
  without its DNS. A rule-set over plain `http://` is not downloaded by the app; the core fetches it, and it is in no
  DNS rule.
- A raycontrol node's own rows, its DNS and the local network of your devices are routed by the app itself, above
  your rules.
- A port knock on a server of your own (`knock`, `nc -z`) through the proxy arrives from the proxy server's address,
  not yours, and a server that opens a port for the address that knocked opens it for the wrong one. Add a
  **Bypass** rule for that host.
- With **Honest connect** on (Settings → Experiments) an app's connection opens only when the destination answered,
  so a closed port or a dead host is the app's own error. For that the first bytes of a TCP connection are read only
  on ports 80 and 443. It works only where the app's connection can wait for the destination: through the VPN with
  the **gVisor** implementation alone (the default; System and Mixed accept the connection at once, and with them
  honest connect is the local proxy's alone), and for SOCKS through the local proxy. And only while no rule needs
  the first bytes on every port. With any of these, everything is read as before, the app is told «connected» at
  once, and honest connect does nothing for TCP:
  - a rule with a **protocol** read off TCP (tls, http, dns, bittorrent, ssh, rdp) or with a `client`, your own JSON
    included;
  - with «DNS routing» on (the default), a **Bypass** rule with a **Domain**: its names are resolved directly, the
    app connects to the real address, and only the first bytes name the connection. **Preset: Russia** adds such a
    rule («Russian services: directly»): with the preset, honest connect does not apply to TCP;
  - any rule with a **Domain**, when apps do not get FakeIP addresses and every connection comes by a real one:
    - FakeIP is off;
    - the phone's **Private DNS** is set to a provider's host name: every app then sends its DNS to that provider,
      past Niko's, so this is so for all apps at once, not for one;
    - your own JSON has a DNS rule that answers from a server it names (or replaces the DNS rules).

  The rules a node's subscription sets do not turn honest connect off: their sets' names get FakeIP addresses in VPN
  mode whatever your settings say, FakeIP off and your own JSON included. Only a provider's **Private DNS**, the
  proxy mode, and your own JSON with a DNS server of its own tagged `dns-fake` leave them without. On a computer
  (Windows, macOS, Linux) a rule of the node's by a set of names keeps honest connect off for TCP: the system's own
  encrypted DNS (DNS over HTTPS or TLS in its settings) cannot be told from the app, and with it every program's
  connections would come by addresses alone, so every connection is sniffed.

  What is not counted: a name one app resolved by its own DNS over HTTPS is known on ports 80 and 443 alone, for
  your rules and the node's alike (on a computer the node's rules by names see every port, as above), and DNS over
  TCP is caught on port 53 alone. On a computer the system's own encrypted DNS does the same to every program: your
  rules with a **Domain** then see its names on ports 80 and 443 alone. The same holds for a connection to
  an address an app got before the rule came (until its DNS record expires), and for devices in the local network
  that use the LAN access with their own DNS.
