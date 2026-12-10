package app

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"net/url"
	"strconv"
	"sync"

	"github.com/hlonglin/unifiedproxy/internal/control"
	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

type fleetSubscriptionSidecar struct {
	NodeName string
	Server   string
	Config   fleet.Sidecar
}

type fleetSubscriptionCache struct {
	mu      sync.Mutex
	models  map[string]*fleetSubscriptionModel
	digests map[string]string
}

type fleetSubscriptionModel struct {
	inbounds map[string]*Inbound
	clients  map[string][]fleetSubscriptionClientRef
	sidecars map[string][]fleet.Sidecar
	err      error
}

type fleetSubscriptionClientRef struct {
	inbound *Inbound
	client  int
}

type fleetSubscriptionNode struct {
	control.SubscriptionNode
	model *fleetSubscriptionModel
}

func (node fleetSubscriptionNode) subscriptionStatus() string {
	if !node.Online || !node.Running {
		return "Offline"
	}
	if !node.Applied {
		return "Pending"
	}
	return "Online"
}

func parseFleetSubscriptionModel(node control.SubscriptionNode) *fleetSubscriptionModel {
	model := &fleetSubscriptionModel{}
	var state State
	if model.err = json.Unmarshal(node.Model, &state); model.err != nil {
		return model
	}
	seedLegacyTraffic(&state, State{})
	model.inbounds = make(map[string]*Inbound, len(state.Inbounds))
	model.clients = make(map[string][]fleetSubscriptionClientRef)
	model.sidecars = make(map[string][]fleet.Sidecar)
	for i := range state.Inbounds {
		inbound := &state.Inbounds[i]
		if model.inbounds[inbound.ID] == nil {
			model.inbounds[inbound.ID] = inbound
		}
		for j, client := range inbound.Clients {
			username := subscriptionUsername(client)
			if username != "" {
				model.clients[username] = append(model.clients[username], fleetSubscriptionClientRef{inbound, j})
			}
		}
	}
	for _, sidecar := range node.Sidecars {
		if sidecar.Enabled && sidecar.Username != "" {
			model.sidecars[sidecar.Username] = append(model.sidecars[sidecar.Username], sidecar)
		}
	}
	return model
}

// Cached models are immutable. Address, applied revision and traffic come
// from the same live store snapshot even when a model is reused.
func (a *App) fleetSubscriptionNodes() []fleetSubscriptionNode {
	cache := &a.fleetSubscriptions
	cache.mu.Lock()
	defer cache.mu.Unlock()
	nodes := a.fleet.store.SubscriptionNodes(cache.digests)
	if cache.models == nil {
		cache.models = make(map[string]*fleetSubscriptionModel)
		cache.digests = make(map[string]string)
	}
	out := make([]fleetSubscriptionNode, 0, len(nodes))
	active := make(map[string]bool, len(nodes))
	for _, node := range nodes {
		active[node.ID] = true
		if node.Digest == "" || cache.digests[node.ID] != node.Digest {
			cache.models[node.ID] = parseFleetSubscriptionModel(node)
			cache.digests[node.ID] = node.Digest
		}
		node.Model, node.Sidecars = nil, nil
		out = append(out, fleetSubscriptionNode{node, cache.models[node.ID]})
	}
	for id := range cache.models {
		if !active[id] {
			delete(cache.models, id)
			delete(cache.digests, id)
		}
	}
	return out
}

func (a *App) refreshFleetSubscriptions() error {
	if a.fleet != nil {
		var clients []Client
		for _, node := range a.fleetSubscriptionNodes() {
			if node.model.err != nil {
				return node.model.err
			}
			for username := range node.model.clients {
				clients = append(clients, Client{Username: username})
			}
			for username := range node.model.sidecars {
				clients = append(clients, Client{Username: username})
			}
		}
		m := a.manager
		m.mu.Lock()
		defer m.mu.Unlock()
		return ensureFleetSubscriptionTokensLocked(m, clients)
	}
	configs := a.localSidecarConfigs()
	if len(configs) == 0 {
		return nil
	}
	m := a.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	clients := allStateClients(m.state.Inbounds)
	for _, s := range configs {
		if s.Enabled && s.Username != "" {
			clients = append(clients, Client{Username: s.Username})
		}
	}
	return ensureFleetSubscriptionTokensLocked(m, clients)
}

func ensureFleetSubscriptionTokensLocked(m *CoreManager, clients []Client) error {
	before := len(m.state.SubscriptionTokens)
	if err := m.ensureSubscriptionTokensLocked(clients); err != nil {
		return err
	}
	if len(m.state.SubscriptionTokens) != before {
		return m.saveLocked()
	}
	return nil
}

func (a *App) fleetSubscriptionSnapshot(path string) (subscriptionSnapshot, subscriptionFormat, bool) {
	m := a.manager
	m.mu.Lock()
	settings := m.state.Settings
	token, format, ok := matchSubscriptionPath(settings, path)
	username := ""
	if ok {
		for user, candidate := range m.state.SubscriptionTokens {
			if candidate == token {
				username = user
				break
			}
		}
	}
	m.mu.Unlock()
	if username == "" {
		return subscriptionSnapshot{}, subscriptionFormatPage, false
	}
	snapshot := subscriptionSnapshot{Settings: settings, Username: username, Token: token}
	for _, node := range a.fleetSubscriptionNodes() {
		if node.Address == "" || node.model.err != nil {
			continue
		}
		for _, ref := range node.model.clients[username] {
			in := *ref.inbound
			in.Name = node.Name + " / " + in.Name
			client := in.Clients[ref.client]
			if usage, ok := node.Traffic[in.ID+":"+client.ID]; ok {
				client.Traffic = subscriptionTrafficStats(usage)
				client.LastOnline = usage.LastOnline
				if node.Applied && usage.ExpiryTime > client.ExpiryTime {
					client.ExpiryTime = usage.ExpiryTime
				}
			}
			if usage, ok := node.Traffic[in.ID]; ok {
				in.Traffic = subscriptionTrafficStats(usage)
			}
			snapshot.Clients = append(snapshot.Clients, subscriptionClient{Inbound: in, Client: client, Server: node.Address, NodeStatus: node.subscriptionStatus()})
		}
		for _, s := range node.model.sidecars[username] {
			snapshot.FleetSidecars = append(snapshot.FleetSidecars, fleetSubscriptionSidecar{NodeName: node.Name, Server: node.Address, Config: s})
		}
	}
	return snapshot, format, len(snapshot.Clients) > 0 || len(snapshot.FleetSidecars) > 0
}

func subscriptionTrafficStats(usage fleet.Usage) TrafficStats {
	return TrafficStats{LegacyCombined: usage.LegacyCombined, AllTimeLegacyCombined: usage.AllTimeLegacyCombined, Up: usage.Up, Down: usage.Down, AllTimeUp: usage.AllTimeUp, AllTimeDown: usage.AllTimeDown}
}

func (a *App) localSidecarConfigs() []fleet.Sidecar {
	n := a.nodeRuntime
	if n == nil && a.standalone != nil {
		n = a.standalone.runtime
	}
	if n == nil {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.applied == nil {
		return nil
	}
	return append([]fleet.Sidecar(nil), n.applied.Sidecars...)
}

func fleetSidecarLinks(snapshot subscriptionSnapshot, defaultServer string) []subscriptionNode {
	nodes := []subscriptionNode{}
	for _, item := range snapshot.FleetSidecars {
		s := item.Config
		name := item.NodeName + " / " + s.ID
		host := valueOr(s.Address, valueOr(item.Server, defaultServer))
		if s.Port < 1 {
			continue
		}
		switch s.Kind {
		case "naive":
			u := url.URL{Scheme: "naive+https", Host: net.JoinHostPort(host, strconv.Itoa(s.Port)), User: url.UserPassword(s.Username, s.Password), Fragment: name}
			nodes = append(nodes, subscriptionNode{Name: name, URL: u.String()})
		case "shadowtls":
			u := url.URL{Scheme: "ss", Host: net.JoinHostPort(host, strconv.Itoa(s.Port)), User: url.User(base64.RawURLEncoding.EncodeToString([]byte(s.Cipher + ":" + s.BackendPassword))), Fragment: name}
			query := url.Values{}
			query.Set("plugin", "shadow-tls;host="+s.ServerName+";password="+s.Password+";version=3")
			u.RawQuery = query.Encode()
			nodes = append(nodes, subscriptionNode{Name: name, URL: u.String()})
		}
	}
	return nodes
}
func fleetSidecarProxies(snapshot subscriptionSnapshot, defaultServer string) []map[string]any {
	proxies := []map[string]any{}
	for _, item := range snapshot.FleetSidecars {
		s := item.Config
		if s.Kind != "shadowtls" || s.Port < 1 {
			continue
		}
		proxies = append(proxies, map[string]any{"name": item.NodeName + " / " + s.ID, "type": "ss", "server": valueOr(s.Address, valueOr(item.Server, defaultServer)), "port": s.Port, "cipher": s.Cipher, "password": s.BackendPassword, "plugin": "shadow-tls", "plugin-opts": map[string]any{"host": s.ServerName, "password": s.Password, "version": 3}})
	}
	return proxies
}
