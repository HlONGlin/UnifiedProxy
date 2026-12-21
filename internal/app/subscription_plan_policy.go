package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/hlonglin/unifiedproxy/internal/control"
	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

// The wire model includes the effective listener settings so existing agents
// can render them. These fields let the controller undo its own changes.
type subscriptionInboundPolicy struct {
	PerClientRateLimit map[string]subscriptionRateLimit `json:"perClientRateLimit,omitempty"`
	BlockedClients     []string                         `json:"blockedClients,omitempty"`
	Bandwidth          *subscriptionBandwidth           `json:"bandwidth,omitempty"`
	RateLimit          *subscriptionRateLimit           `json:"rateLimit,omitempty"`
	SpeedLimit         int                              `json:"speedLimit,omitempty"`
}

type subscriptionBandwidth struct {
	Up                    string `json:"up,omitempty"`
	Down                  string `json:"down,omitempty"`
	IgnoreClientBandwidth bool   `json:"ignoreClientBandwidth,omitempty"`
}

type subscriptionRateLimit struct {
	UpMbps   int    `json:"upMbps,omitempty"`
	DownMbps int    `json:"downMbps,omitempty"`
	Mode     string `json:"mode,omitempty"`   // "total" | "per-conn"
	Engine   string `json:"engine,omitempty"` // "hysteria2-native" | "userspace-relay"
}

func clearSubscriptionPolicy(state *State) {
	for index := range state.Inbounds {
		inbound := &state.Inbounds[index]
		policy, ok := state.SubscriptionPolicy[inbound.ID]
		if !ok {
			continue
		}
		for index := range inbound.Clients {
			if slices.Contains(policy.BlockedClients, inbound.Clients[index].ID) {
				inbound.Clients[index].Enabled = true
			}
		}
		if bandwidth := policy.Bandwidth; bandwidth != nil {
			inbound.Hysteria.Up = bandwidth.Up
			inbound.Hysteria.Down = bandwidth.Down
			inbound.Hysteria.IgnoreClientBandwidth = bandwidth.IgnoreClientBandwidth
		}
	}
	state.SubscriptionPolicy = nil
}

func supportsPlanSpeedLimit(inbound Inbound) bool {
	return inbound.Native == nil && (inbound.Type == "wireguard" || len(inbound.Clients) == 1) && supportsSubscriptionPlan(inbound)
}

func supportsSubscriptionPlan(inbound Inbound) bool {
	if inbound.Native != nil {
		return false
	}
	switch inbound.Type {
	case "mixed", "http", "socks":
		return !inbound.SimpleAuthConfigured || inbound.SimpleAuthEnabled
	default:
		return true
	}
}

func applySubscriptionPolicy(id string, state *State, store subscriptionPlanStore, now time.Time) error {
	owners := map[subscriptionPlanMember]subscriptionPlan{}
	for _, plan := range store.Plans {
		for _, member := range plan.Members {
			if member.NodeID == id {
				owners[member] = plan
			}
		}
	}
	for index := range state.Inbounds {
		inbound := &state.Inbounds[index]
		var policy subscriptionInboundPolicy
		for index := range inbound.Clients {
			client := &inbound.Clients[index]
			plan, ok := owners[subscriptionPlanMember{id, inbound.ID, client.ID}]
			if !ok {
				continue
			}
			if !supportsSubscriptionPlan(*inbound) {
				return fmt.Errorf("入站 %s 的身份验证配置无法用于订阅方案", inbound.Name)
			}
			if plan.suspended(now) && client.Enabled {
				client.Enabled = false
				policy.BlockedClients = append(policy.BlockedClients, client.ID)
			}
			up, down := plan.effectiveUpMbps(), plan.effectiveDownMbps()
			if up <= 0 && down <= 0 {
				continue
			}
			if !supportsPlanSpeedLimit(*inbound) {
				return fmt.Errorf("入站 %s：多用户共享入站请先使用一键独立端口隔离后再限速", inbound.Name)
			}
			mode := plan.effectiveSpeedLimitMode()
			policy.SpeedLimit = max(up, down)
			if inbound.Type == "wireguard" {
				if policy.PerClientRateLimit == nil {
					policy.PerClientRateLimit = map[string]subscriptionRateLimit{}
				}
				policy.PerClientRateLimit[client.ID] = subscriptionRateLimit{UpMbps: up, DownMbps: down, Mode: mode, Engine: "wireguard-native"}
			} else if inbound.Type == "hysteria2" && up > 0 && down > 0 {
				hysteria := &inbound.Hysteria
				policy.Bandwidth = &subscriptionBandwidth{hysteria.Up, hysteria.Down, hysteria.IgnoreClientBandwidth}
				policy.RateLimit = &subscriptionRateLimit{
					UpMbps: up, DownMbps: down, Mode: mode, Engine: "hysteria2-native",
				}
				hysteria.Up = limitedHysteriaBandwidth(hysteria.Up, up)
				hysteria.Down = limitedHysteriaBandwidth(hysteria.Down, down)
				// A nonzero receive rate with this flag rejects clients asking
				// for BBR in place of the negotiated Brutal connection rate.
				hysteria.IgnoreClientBandwidth = true
			} else {
				policy.RateLimit = &subscriptionRateLimit{
					UpMbps: up, DownMbps: down, Mode: mode, Engine: "userspace-relay",
				}
			}
		}
		if len(policy.BlockedClients) > 0 || policy.Bandwidth != nil || len(policy.PerClientRateLimit) > 0 || policy.RateLimit != nil {
			if state.SubscriptionPolicy == nil {
				state.SubscriptionPolicy = map[string]subscriptionInboundPolicy{}
			}
			state.SubscriptionPolicy[inbound.ID] = policy
		}
	}
	return nil
}

func limitedHysteriaBandwidth(current string, limit int) string {
	// Retain an existing lower limit when it uses Mihomo's bandwidth units.
	var amount float64
	var unit string
	if _, err := fmt.Sscanf(strings.ToLower(strings.TrimSpace(current)), "%f%s", &amount, &unit); err == nil {
		factor := map[string]float64{"bps": 0.000001, "kbps": 0.001, "mbps": 1, "gbps": 1000}[unit]
		if rate := amount * factor; rate > 0 && rate <= float64(limit) {
			return current
		}
	}
	return fmt.Sprintf("%d Mbps", limit)
}

func (store *subscriptionPlanStore) rememberPolicyNodes() {
	nodes := map[string]bool{}
	for _, id := range store.PolicyNodes {
		nodes[id] = true
	}
	for _, plan := range store.Plans {
		for _, member := range plan.Members {
			nodes[member.NodeID] = true
		}
	}
	store.PolicyNodes = slices.Sorted(maps.Keys(nodes))
}

func (f *fleetConsole) publishWithSubscriptionPlans(id string, state State, certificates []fleet.Certificate,
	sidecars []fleet.Sidecar, store subscriptionPlanStore, now time.Time) (*fleet.DesiredState, error) {
	clearSubscriptionPolicy(&state)
	if err := applySubscriptionPolicy(id, &state, store, now); err != nil {
		return nil, err
	}
	return f.publishFleetState(id, state, certificates, sidecars)
}

func (f *fleetConsole) publishFleetState(id string, state State, certificates []fleet.Certificate, sidecars []fleet.Sidecar) (*fleet.DesiredState, error) {
	desired, err := prepareFleetState(state, certificates, sidecars)
	if err != nil {
		return nil, err
	}
	return f.store.SetDesired(id, desired)
}

func prepareFleetState(state State, certificates []fleet.Certificate, sidecars []fleet.Sidecar) (fleet.DesiredState, error) {
	// Wire YAML is a stable projection. Local clocks enforce per-client expiry.
	yaml, err := renderStateConfigAt(state, 0)
	if err != nil {
		return fleet.DesiredState{}, err
	}
	model, err := json.Marshal(state)
	if err != nil {
		return fleet.DesiredState{}, err
	}
	return fleet.DesiredState{MihomoYAML: string(yaml), Model: model, Certificates: certificates, Sidecars: sidecars}, nil
}

func (f *fleetConsole) syncSubscriptionPolicies(store subscriptionPlanStore, nodes func(string) *control.Node, now time.Time) error {
	// Work from the last published model so metering never publishes unrelated
	// changes from an editor's draft.
	var syncErr error
	activeNodes := map[string]bool{}
	for _, plan := range store.Plans {
		for _, member := range plan.Members {
			activeNodes[member.NodeID] = true
		}
	}
	var remaining []string
	for _, id := range store.PolicyNodes {
		node := nodes(id)
		var err error
		switch {
		case node == nil:
		case node.Revoked || node.Desired == nil:
			remaining = append(remaining, id)
			continue
		default:
			err = f.syncSubscriptionPolicy(node, store, now)
		}
		if err != nil {
			syncErr = errors.Join(syncErr, fmt.Errorf("%s: %w", id, err))
		}
		if err != nil || activeNodes[id] {
			remaining = append(remaining, id)
		}
	}
	if !slices.Equal(store.PolicyNodes, remaining) {
		store.PolicyNodes = remaining
		syncErr = errors.Join(syncErr, f.saveSubscriptionPlans(store))
	}
	return syncErr
}

func (f *fleetConsole) syncSubscriptionPolicy(node *control.Node, store subscriptionPlanStore, now time.Time) error {
	var state State
	if err := json.Unmarshal(node.Desired.Model, &state); err != nil {
		return err
	}
	oldPolicy := state.SubscriptionPolicy
	clearSubscriptionPolicy(&state)
	if err := applySubscriptionPolicy(node.ID, &state, store, now); err != nil {
		return err
	}
	if maps.EqualFunc(oldPolicy, state.SubscriptionPolicy, func(left, right subscriptionInboundPolicy) bool {
		return subscriptionBandwidthEqual(left.Bandwidth, right.Bandwidth) &&
			subscriptionRateLimitEqual(left.RateLimit, right.RateLimit) &&
			maps.Equal(left.PerClientRateLimit, right.PerClientRateLimit) && left.SpeedLimit == right.SpeedLimit &&
			slices.Equal(left.BlockedClients, right.BlockedClients)
	}) {
		return nil
	}
	_, err := f.publishFleetState(node.ID, state, node.Desired.Certificates, node.Desired.Sidecars)
	return err
}

func subscriptionBandwidthEqual(left, right *subscriptionBandwidth) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func subscriptionRateLimitEqual(left, right *subscriptionRateLimit) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}
