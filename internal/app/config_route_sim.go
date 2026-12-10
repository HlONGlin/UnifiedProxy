package app

import (
	"errors"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

type routeSimInput struct {
	Host    string `json:"host"`
	IP      string `json:"ip"`
	Port    int    `json:"port"`
	Network string `json:"network"`
	address netip.Addr
}

type routeSimResult struct {
	Rule          string `json:"rule,omitempty"`
	Target        string `json:"target,omitempty"`
	Indeterminate bool   `json:"indeterminate,omitempty"`
}

func simulateMihomoRoute(state State, input *routeSimInput) (routeSimResult, error) {
	if input == nil {
		return routeSimResult{}, errors.New("missing route input")
	}
	input.Host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(input.Host)), ".")
	input.IP = strings.TrimSpace(input.IP)
	input.Network = strings.ToLower(strings.TrimSpace(input.Network))
	if input.IP == "" {
		if addr, err := netip.ParseAddr(input.Host); err == nil {
			input.IP = addr.String()
			input.Host = ""
		}
	}
	if input.IP != "" {
		var err error
		input.address, err = netip.ParseAddr(input.IP)
		if err != nil {
			return routeSimResult{}, errors.New("invalid destination IP")
		}
	}
	if input.Host == "" && !input.address.IsValid() || input.Port < 0 || input.Port > 65535 ||
		(input.Network != "" && input.Network != "tcp" && input.Network != "udp") {
		return routeSimResult{}, errors.New("enter a destination host or IP, with an optional port and TCP/UDP")
	}

	basics, err := normalizeMihomoBasics(effectiveMihomoBasics(state))
	if err != nil {
		return routeSimResult{}, err
	}
	outbounds, err := normalizeMihomoOutbounds(state.Outbounds)
	if err != nil {
		return routeSimResult{}, err
	}
	rules, err := normalizeMihomoRoutingRules(state.RoutingRules, outbounds)
	if err != nil {
		return routeSimResult{}, err
	}
	_, _, compiled, err := compileMihomoBasics(basics, outbounds, rules)
	if err != nil {
		return routeSimResult{}, err
	}
	switch basics.Mode {
	case "global":
		return routeSimResult{Target: "GLOBAL"}, nil
	case "direct":
		return routeSimResult{Target: "DIRECT"}, nil
	}
	for _, rule := range compiled {
		spec := strings.TrimSuffix(rule, ",no-resolve")
		end := strings.LastIndexByte(spec, ',')
		target := spec[end+1:]
		kind, payload, _ := strings.Cut(spec[:end], ",")
		matched, known := matchRouteRule(kind, payload, *input)
		if !known {
			return routeSimResult{Rule: rule, Indeterminate: true}, nil
		}
		if matched && target != "PASS" && target != "PASS-RULE" {
			return routeSimResult{Rule: rule, Target: target}, nil
		}
	}
	return routeSimResult{}, nil
}

func matchRouteRule(kind, payload string, input routeSimInput) (matched, known bool) {
	host := input.Host
	domain := strings.ToLower(strings.TrimSuffix(payload, "."))
	switch kind {
	case "MATCH":
		return true, true
	case "DOMAIN":
		return host != "" && host == domain, true
	case "DOMAIN-SUFFIX":
		return host != "" && (host == domain || strings.HasSuffix(host, "."+domain)), true
	case "DOMAIN-KEYWORD":
		return host != "" && strings.Contains(host, domain), true
	case "DOMAIN-REGEX":
		matched, _ := regexp.MatchString(payload, host)
		return host != "" && matched, true
	case "IP-CIDR", "IP-CIDR6":
		prefix, err := netip.ParsePrefix(payload)
		return err == nil && prefix.Contains(input.address), input.address.IsValid()
	case "DST-PORT":
		for _, segment := range strings.Split(payload, "/") {
			start, end, span := strings.Cut(segment, "-")
			low, _ := strconv.Atoi(strings.TrimSpace(start))
			high := low
			if span {
				high, _ = strconv.Atoi(strings.TrimSpace(end))
			}
			if input.Port >= low && input.Port <= high {
				return true, true
			}
		}
		return false, input.Port != 0
	case "NETWORK":
		return strings.EqualFold(input.Network, payload), input.Network != ""
	case "AND", "OR", "NOT":
		conditions, err := splitMihomoLogicalPayload(payload)
		if err != nil {
			return false, false
		}
		if kind == "NOT" {
			if len(conditions) != 1 {
				return false, false
			}
			child, value, _ := strings.Cut(conditions[0], ",")
			match, known := matchRouteRule(strings.TrimSpace(child), strings.TrimSpace(value), input)
			return !match, known
		}
		uncertain := false
		for _, condition := range conditions {
			child, value, _ := strings.Cut(strings.TrimSuffix(condition, ",no-resolve"), ",")
			match, known := matchRouteRule(strings.ToUpper(strings.TrimSpace(child)), strings.TrimSpace(value), input)
			if known && (kind == "AND" && !match || kind == "OR" && match) {
				return match, true
			}
			uncertain = uncertain || !known
		}
		return kind == "AND", !uncertain
	}
	return false, false
}
