package app

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

type wgKeys struct {
	PrivateKey   string `json:"privateKey"`
	PublicKey    string `json:"publicKey"`
	PresharedKey string `json:"presharedKey"`
}

func wgKey(s string) ([]byte, error) {
	b, e := base64.StdEncoding.Strict().DecodeString(s)
	if e != nil || len(b) != 32 || len(s) != 44 || string(b) == string(make([]byte, 32)) {
		return nil, fmt.Errorf("invalid WireGuard key")
	}
	return b, nil
}

func deriveWireGuardPublicKey(s string) (string, error) {
	b, e := wgKey(s)
	if e != nil {
		return "", e
	}
	k, e := ecdh.X25519().NewPrivateKey(b)
	if e != nil {
		return "", e
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

func generateWireGuardKeyPair() (wgKeys, error) {
	var buf [64]byte
	rand.Read(buf[:])
	buf[0] &= 248
	buf[31] = buf[31]&127 | 64
	k := wgKeys{PrivateKey: base64.StdEncoding.EncodeToString(buf[:32]), PresharedKey: base64.StdEncoding.EncodeToString(buf[32:])}
	var err error
	k.PublicKey, err = deriveWireGuardPublicKey(k.PrivateKey)
	return k, err
}

func (w *WireGuardSettings) UnmarshalJSON(data []byte) error {
	type settings WireGuardSettings
	v := settings{PersistentKeepalive: 25}
	if e := json.Unmarshal(data, &v); e != nil {
		return e
	}
	*w = WireGuardSettings(v)
	w.keepaliveSet = true
	return nil
}

func wgList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

func wgHost(s string) bool {
	if ip, e := netip.ParseAddr(s); e == nil {
		return ip.Zone() == ""
	}
	return s != "" && len(s) <= 253 && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-_") == ""
}

func normalizeWG(i *Inbound) error {
	w := &i.WireGuard
	if i.Port < 1 || i.Port > 65535 || i.Native != nil {
		return fmt.Errorf("invalid WireGuard listener")
	}
	i.UDP = true
	if w.PrivateKey == "" {
		k, e := generateWireGuardKeyPair()
		if e != nil {
			return e
		}
		w.PrivateKey = k.PrivateKey
	}
	if w.PersistentKeepalive == 0 && !w.keepaliveSet {
		w.PersistentKeepalive = 25
	}
	var e error
	w.PublicKey, e = deriveWireGuardPublicKey(w.PrivateKey)
	if e != nil {
		return e
	}
	w.Address = valueOr(w.Address, "10.66.0.1/24")
	w.DNS = valueOr(w.DNS, "1.1.1.1, 8.8.8.8")
	if len(wgList(w.DNS)) == 0 || w.AllowedIPs != "" && len(wgList(w.AllowedIPs)) == 0 {
		return fmt.Errorf("invalid WireGuard DNS or AllowedIPs")
	}
	if w.MTU == 0 {
		w.MTU = 1420
	}
	if w.MTU < 1280 || w.MTU > 1500 || w.PersistentKeepalive < 0 || w.PersistentKeepalive > 65535 || len(w.Reserved) != 0 && len(w.Reserved) != 3 || w.Endpoint != "" && !wgHost(w.Endpoint) {
		return fmt.Errorf("invalid WireGuard MTU, keepalive, reserved or endpoint")
	}
	for _, v := range w.Reserved {
		if v < 0 || v > 255 {
			return fmt.Errorf("invalid WireGuard reserved byte")
		}
	}
	for _, s := range wgList(w.DNS) {
		if _, e := netip.ParseAddr(s); e != nil {
			return fmt.Errorf("invalid DNS address")
		}
	}
	for _, s := range wgList(w.AllowedIPs) {
		if _, e := netip.ParsePrefix(s); e != nil {
			return fmt.Errorf("invalid AllowedIPs")
		}
	}
	names := map[string]bool{}
	keys := map[string]bool{w.PublicKey: true}
	ids := map[string]bool{}
	for n := range i.Clients {
		c := &i.Clients[n]
		name := subscriptionUsername(*c)
		if name != "" && names[name] {
			return fmt.Errorf("duplicate WireGuard subscription username")
		}
		names[name] = true
		if c.WGPrivateKey == "" && c.WGPublicKey == "" {
			k, e := generateWireGuardKeyPair()
			if e != nil {
				return e
			}
			c.WGPrivateKey = k.PrivateKey
		}
		if c.WGPrivateKey != "" {
			c.WGPublicKey, e = deriveWireGuardPublicKey(c.WGPrivateKey)
			if e != nil {
				return e
			}
		}
		if _, e = wgKey(c.WGPublicKey); e != nil {
			return e
		}
		if c.WGPresharedKey != "" {
			if _, e = wgKey(c.WGPresharedKey); e != nil {
				return e
			}
		}
		if keys[c.WGPublicKey] || c.ID != "" && ids[c.ID] {
			return fmt.Errorf("duplicate WireGuard peer")
		}
		keys[c.WGPublicKey] = true
		ids[c.ID] = true
		if w.Address6 == "" && c.WGAddress6 != "" {
			return fmt.Errorf("IPv6 tunnel disabled")
		}
	}
	for family, s := range []string{w.Address, w.Address6} {
		if s == "" {
			continue
		}
		p, e := netip.ParsePrefix(s)
		if e != nil || p.Addr().Is4() != (family == 0) || p.Addr().Is4In6() {
			return fmt.Errorf("invalid WireGuard network")
		}
		base := p.Masked().Addr()
		used := map[netip.Addr]bool{base: true}
		usable := func(a netip.Addr) bool { return p.Contains(a) && !used[a] && (family == 1 || p.Contains(a.Next())) }
		if !usable(p.Addr()) {
			return fmt.Errorf("invalid WireGuard server address")
		}
		used[p.Addr()] = true
		var missing []*string
		for n := range i.Clients {
			a := &i.Clients[n].WGAddress
			if family == 1 {
				a = &i.Clients[n].WGAddress6
			}
			if *a == "" {
				missing = append(missing, a)
				continue
			}
			h, e := netip.ParsePrefix(*a)
			if e != nil || h.Bits() != base.BitLen() || !usable(h.Addr()) {
				return fmt.Errorf("invalid or duplicate WireGuard client address %s", *a)
			}
			used[h.Addr()] = true
		}
		next := base.Next()
		for _, a := range missing {
			for used[next] {
				next = next.Next()
			}
			if !usable(next) {
				return fmt.Errorf("WireGuard subnet exhausted")
			}
			*a = netip.PrefixFrom(next, next.BitLen()).String()
			next = next.Next()
		}
	}
	return nil
}

func wgAddresses(c Client) []string {
	a := []string{c.WGAddress}
	if c.WGAddress6 != "" {
		a = append(a, c.WGAddress6)
	}
	return a
}

func wgAllowed(w WireGuardSettings) string {
	if w.AllowedIPs != "" {
		return strings.Join(wgList(w.AllowedIPs), ", ")
	}
	if w.Address6 != "" {
		return "0.0.0.0/0, ::/0"
	}
	return "0.0.0.0/0"
}

func wgTarget(i Inbound, s string) string {
	return net.JoinHostPort(valueOr(i.WireGuard.Endpoint, strings.Trim(s, "[]")), strconv.Itoa(i.Port))
}

func buildWireGuardClientConfig(i Inbound, c Client, s string) (string, error) {
	w := i.WireGuard
	if c.WGPrivateKey == "" || !wgHost(valueOr(w.Endpoint, strings.Trim(s, "[]"))) {
		return "", fmt.Errorf("missing WireGuard private key or invalid endpoint")
	}
	conf := fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = %s\nDNS = %s\nMTU = %d\n\n[Peer]\nPublicKey = %s\n", c.WGPrivateKey, strings.Join(wgAddresses(c), ", "), strings.Join(wgList(w.DNS), ", "), w.MTU, w.PublicKey)
	if c.WGPresharedKey != "" {
		conf += "PresharedKey = " + c.WGPresharedKey + "\n"
	}
	conf += fmt.Sprintf("Endpoint = %s\nAllowedIPs = %s\n", wgTarget(i, s), wgAllowed(w))
	if w.PersistentKeepalive > 0 {
		conf += fmt.Sprintf("PersistentKeepalive = %d\n", w.PersistentKeepalive)
	}
	return conf, nil
}

func wgLink(i Inbound, c Client, s string) string {
	if c.WGPrivateKey == "" {
		return ""
	}
	w := i.WireGuard
	q := url.Values{"publickey": {w.PublicKey}, "address": {strings.Join(wgAddresses(c), ",")}, "dns": {w.DNS}, "mtu": {strconv.Itoa(w.MTU)}, "keepalive": {strconv.Itoa(w.PersistentKeepalive)}, "allowedips": {wgAllowed(w)}}
	if c.WGPresharedKey != "" {
		q.Set("presharedkey", c.WGPresharedKey)
	}
	if len(w.Reserved) == 3 {
		q.Set("reserved", fmt.Sprintf("%d,%d,%d", w.Reserved[0], w.Reserved[1], w.Reserved[2]))
	}
	return "wireguard://" + url.QueryEscape(c.WGPrivateKey) + "@" + wgTarget(i, s) + "?" + q.Encode() + "#" + url.PathEscape(subscriptionNodeName(i))
}

func wgProxy(i Inbound, c Client, s string, sing bool) map[string]any {
	if c.WGPrivateKey == "" {
		return nil
	}
	w := i.WireGuard
	p := map[string]any{"type": "wireguard", "server": valueOr(w.Endpoint, strings.Trim(s, "[]")), "mtu": w.MTU}
	if len(w.Reserved) > 0 {
		reserved := make([]any, len(w.Reserved))
		for n, v := range w.Reserved {
			reserved[n] = v
		}
		p["reserved"] = reserved
	}
	if sing {
		p["tag"] = subscriptionNodeName(i)
		p["server_port"] = i.Port
		p["local_address"] = wgAddresses(c)
		p["private_key"] = c.WGPrivateKey
		p["peer_public_key"] = w.PublicKey
		if c.WGPresharedKey != "" {
			p["pre_shared_key"] = c.WGPresharedKey
		}
		return p
	}
	p["name"] = subscriptionNodeName(i)
	p["port"] = i.Port
	p["ip"] = strings.Split(c.WGAddress, "/")[0]
	if c.WGAddress6 != "" {
		p["ipv6"] = strings.Split(c.WGAddress6, "/")[0]
	}
	p["udp"] = true
	p["private-key"] = c.WGPrivateKey
	p["public-key"] = w.PublicKey
	p["dns"] = wgList(w.DNS)
	p["remote-dns-resolve"] = true
	p["persistent-keepalive"] = w.PersistentKeepalive
	if c.WGPresharedKey != "" {
		p["pre-shared-key"] = c.WGPresharedKey
	}
	return p
}

func (a *App) handleWireGuardConf(w http.ResponseWriter, r *http.Request) {
	a.writeWireGuardConf(w, r, subscriptionServerHost(r))
}

func (a *App) writeWireGuardConf(w http.ResponseWriter, r *http.Request, s string) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != "GET" {
		w.WriteHeader(405)
		return
	}
	a.manager.mu.Lock()
	state := copyState(a.manager.state)
	a.manager.mu.Unlock()
	for _, i := range state.Inbounds {
		if i.Type != "wireguard" || i.ID != r.URL.Query().Get("inboundId") {
			continue
		}
		for _, c := range i.Clients {
			if c.ID != r.URL.Query().Get("clientId") {
				continue
			}
			if host, _, err := net.SplitHostPort(s); err == nil {
				s = host
			}
			conf, e := buildWireGuardClientConfig(i, c, s)
			if e != nil {
				writeJSON(w, 400, apiResponse{Message: e.Error()})
				return
			}
			data, e := yaml.Marshal(subscriptionProxy(i, c, s))
			if e != nil {
				writeJSON(w, 500, apiResponse{Message: e.Error()})
				return
			}
			name := strings.Trim(strings.Map(func(r rune) rune {
				if unicode.IsLetter(r) || unicode.IsDigit(r) {
					return r
				}
				return '-'
			}, c.Name), "-")
			if name == "" {
				name = "client"
			}
			writeJSON(w, 200, apiResponse{OK: true, Data: map[string]string{"conf": conf, "link": wgLink(i, c, s), "clashYaml": string(data), "filename": "wg-" + name + ".conf"}})
			return
		}
	}
	writeJSON(w, 404, apiResponse{Message: "WireGuard client not found"})
}
