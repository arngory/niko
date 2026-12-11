package nikoredact

import (
	"net/url"
	"strings"
	"unicode"
)

// NodeHosts is RayRows.nodeHosts: the names that give a node away in the log, its address, the names its profile
// links dial or present (the server, the TLS names, its own Yggdrasil peer) and its DoH host. A REALITY name is a
// public site's (cover, github.com) unless it is under one of the node's own names (self-steal). A node known only
// by its address has no names to tell them apart: its REALITY names count as its own, a cover among them goes too.
// The public peers (niko-ygg-via) are not the user's and stay readable.
func NodeHosts(host, doh string, links []string) []string {
	own := []string{host}
	if u := httpURL(doh); u != nil {
		own = append(own, hostOf(u))
	}
	var realityNames []string
	for _, link := range links {
		_, rest, ok := strings.Cut(link, "://")
		if !ok {
			rest = link
		}
		u := httpURL("https://" + rest)
		if u == nil {
			continue
		}
		own = append(own, hostOf(u))
		query := u.Query()
		if ygg := query.Get("niko-ygg"); ygg != "" {
			peer, _, _ := strings.Cut(ygg, ";")
			_, peerRest, ok := strings.Cut(peer, "://")
			if !ok {
				peerRest = peer
			}
			if p := httpURL("https://" + peerRest); p != nil {
				own = append(own, hostOf(p))
			}
		}
		for _, key := range []string{"sni", "tlsServerName"} {
			name := query.Get(key)
			if !query.Has(key) {
				continue
			}
			if query.Get("security") == "reality" {
				realityNames = append(realityNames, name)
			} else {
				own = append(own, name)
			}
		}
	}
	var domains []string
	for _, name := range own {
		if strings.IndexFunc(name, unicode.IsLetter) < 0 || !strings.Contains(name, ".") || name == "inner" {
			continue
		}
		_, parent, _ := strings.Cut(name, ".")
		for _, d := range []string{name, parent} {
			if strings.Contains(d, ".") {
				domains = append(domains, d)
			}
		}
	}
	if len(domains) == 0 {
		own = append(own, realityNames...)
	} else {
		for _, name := range realityNames {
			for _, d := range domains {
				if name == d || strings.HasSuffix(name, "."+d) {
					own = append(own, name)
					break
				}
			}
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, name := range own {
		name = strings.Trim(name, "[]")
		if strings.TrimSpace(name) == "" || name == "inner" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// plainSegments are path words of subscription links that are not secrets: they stay readable in the log.
var plainSegments = map[string]bool{
	"subscribe": true, "subscription": true, "subscriptions": true, "download": true, "downloads": true,
	"client": true, "clients": true, "config": true, "configs": true, "profile": true, "profiles": true,
	"singbox": true, "sing-box": true, "clashmeta": true, "clash-meta": true, "v2rayng": true, "nekobox": true,
	"v2ray-json": true, "sing-box-json": true, "outline-json": true,
}

// plainFile is a known file name (config.yaml); a token with an extension (/qwhzkrtmbvplxnae.txt) is still a token.
var plainFiles = map[string]bool{
	"config": true, "configs": true, "sub": true, "subscribe": true, "subscription": true, "clash": true,
	"mihomo": true, "nodes": true, "proxies": true, "proxy": true, "singbox": true, "sing-box": true, "v2ray": true,
	"list": true,
}

var plainExtensions = map[string]bool{"txt": true, "yaml": true, "yml": true, "json": true, "conf": true, "list": true}

func plainFile(segment string) bool {
	name, extension, ok := strings.Cut(strings.ToLower(segment), ".")
	return ok && plainFiles[name] && plainExtensions[extension]
}

// SubscriptionSecrets is RayRows.subscriptionSecrets: the secrets of a subscription link's path, as they stand in the
// log (encoded): every segment of 8 chars or more but known plain words (subscribe, client) and file names
// (config.yaml). Wider than Log's rule for any URL (16+ mixed, 24+ unbroken): a panel's token may be short or have no
// digits (/sub/ab12cd34ef, /sub/qwhzkrtmbvplxnae). A token in the query is redacted by its name already.
func SubscriptionSecrets(link string) []string {
	u := httpURL(link)
	if u == nil {
		return nil
	}
	var out []string
	for _, segment := range strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/") {
		if len(segment) >= 8 && !plainSegments[strings.ToLower(segment)] && !plainFile(segment) {
			out = append(out, segment)
		}
	}
	return out
}

// httpURL is an http(s) URL with a host, as OkHttp's toHttpUrlOrNull takes one; nil otherwise.
func httpURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return nil
	}
	return u
}

// hostOf is a URL's host as OkHttp gives it: lower case, an IPv6 address without its brackets.
func hostOf(u *url.URL) string { return strings.ToLower(u.Hostname()) }
