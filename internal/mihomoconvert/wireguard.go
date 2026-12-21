package convert

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// WireGuard accepts a single peer. Never interpret wg-quick hooks as commands.
func WireGuard(raw string) (map[string]any, error) {
	bad := fmt.Errorf("invalid WireGuard configuration")
	q := url.Values{}
	var name, host, port string
	if strings.HasPrefix(strings.ToLower(raw), "[interface]") {
		section := ""
		for _, line := range strings.Split(raw, "\n") {
			line, _, _ = strings.Cut(line, "#")
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if strings.EqualFold(line, "[Interface]") && section == "" {
				section = "interface"
				continue
			}
			if strings.EqualFold(line, "[Peer]") && section == "interface" {
				section = "peer"
				continue
			}
			key, val, ok := strings.Cut(line, "=")
			if !ok {
				return nil, bad
			}
			key = strings.ToLower(strings.TrimSpace(key))
			val = strings.TrimSpace(val)
			if key == "address" || key == "dns" || key == "allowedips" {
				q.Add(key, val)
			} else {
				q.Set(key, val)
			}
		}
		if section != "peer" {
			return nil, bad
		}
		var err error
		host, port, err = net.SplitHostPort(q.Get("endpoint"))
		if err != nil {
			return nil, bad
		}
	} else {
		u, err := url.Parse(raw)
		if err != nil || u.User == nil {
			return nil, bad
		}
		name, host, port = u.Fragment, u.Hostname(), u.Port()
		for k, v := range u.Query() {
			q[strings.ToLower(k)] = v
		}
		q.Set("privatekey", u.User.Username())
	}
	n, e := strconv.Atoi(port)
	if e != nil || n < 1 || n > 65535 || host == "" {
		return nil, bad
	}
	if name == "" {
		name = "WG-" + host
	}
	p := map[string]any{"type": "wireguard", "name": name, "server": host, "port": n, "udp": true, "private-key": q.Get("privatekey"), "public-key": q.Get("publickey")}
	if v := q.Get("presharedkey"); v != "" {
		p["pre-shared-key"] = v
	}
	list := func(k string) []string {
		return strings.FieldsFunc(strings.Join(q[k], ","), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	}
	for _, s := range list("address") {
		ip, _, _ := strings.Cut(s, "/")
		a, e := netip.ParseAddr(ip)
		if e != nil {
			return nil, bad
		}
		if strings.Contains(s, "/") {
			if _, e := netip.ParsePrefix(s); e != nil {
				return nil, bad
			}
		}
		if a.Is4() {
			p["ip"] = ip
		} else {
			p["ipv6"] = ip
		}
	}
	if dns := list("dns"); len(dns) > 0 {
		p["remote-dns-resolve"] = true
		p["dns"] = dns
	}
	if allowed := list("allowedips"); len(allowed) > 0 {
		p["allowed-ips"] = allowed
	}
	for _, k := range []string{"mtu", "persistentkeepalive", "keepalive"} {
		if s := q.Get(k); s != "" {
			v, e := strconv.Atoi(s)
			if e != nil || v < 0 || v > 65535 {
				return nil, bad
			}
			key := "persistent-keepalive"
			if k == "mtu" {
				key = k
			}
			p[key] = v
		}
	}
	var reserved []int
	for _, s := range list("reserved") {
		v, e := strconv.Atoi(s)
		if e != nil || v < 0 || v > 255 {
			return nil, bad
		}
		reserved = append(reserved, v)
	}
	if len(reserved) > 0 {
		if len(reserved) != 3 {
			return nil, bad
		}
		p["reserved"] = reserved
	}
	return p, nil
}
