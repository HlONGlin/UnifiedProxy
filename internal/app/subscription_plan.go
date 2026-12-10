package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hlonglin/unifiedproxy/internal/control"
	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

const subscriptionPlanFile = "subscription-plans.json"
const subscriptionPlanPrefix = "/api/subscription-plans/"

type subscriptionPlanMember struct {
	NodeID    string `json:"nodeId"`
	InboundID string `json:"inboundId"`
	ClientID  string `json:"clientId"`
}

type subscriptionPlanInput struct {
	Name         string                   `json:"name"`
	Enabled      bool                     `json:"enabled"`
	TrafficLimit uint64                   `json:"trafficLimit"`
	ExpiryTime   int64                    `json:"expiryTime"`
	SpeedLimit   int                      `json:"speedLimit"`
	ResetPeriod  string                   `json:"resetPeriod"`
	Members      []subscriptionPlanMember `json:"members"`
}

type subscriptionPlanCounters struct {
	Up     uint64 `json:"up"`
	Down   uint64 `json:"down"`
	Legacy uint64 `json:"legacy,omitempty"`
}

type subscriptionPlan struct {
	subscriptionPlanInput
	ID               string                              `json:"id"`
	Token            string                              `json:"token"`
	LastTrafficReset time.Time                           `json:"lastTrafficReset"`
	Uploaded         uint64                              `json:"uploaded"`
	Downloaded       uint64                              `json:"downloaded"`
	LegacyCombined   uint64                              `json:"legacyCombined,omitempty"`
	Samples          map[string]subscriptionPlanCounters `json:"samples,omitempty"`
}

type subscriptionPlanStore struct {
	Plans       []subscriptionPlan `json:"plans"`
	PolicyNodes []string           `json:"policyNodes,omitempty"`
}

type subscriptionPlanNode struct {
	subscriptionPlanMember
	NodeName    string `json:"nodeName"`
	Address     string `json:"address"`
	InboundName string `json:"inboundName"`
	Type        string `json:"type"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	PlanID      string `json:"planId,omitempty"`
	SpeedLimit  bool   `json:"supportsSpeedLimit"`
}

type subscriptionPlanView struct {
	subscriptionPlanInput
	ID             string `json:"id"`
	PageURL        string `json:"pageURL"`
	ClashURL       string `json:"clashURL"`
	Uploaded       uint64 `json:"uploaded"`
	Downloaded     uint64 `json:"downloaded"`
	LegacyCombined uint64 `json:"legacyCombined"`
	Suspended      bool   `json:"suspended"`
	Expired        bool   `json:"expired"`
	PendingNodes   int    `json:"pendingNodes"`
}

func loadSubscriptionPlans(dir string) (subscriptionPlanStore, error) {
	var store subscriptionPlanStore
	err := fleet.ReadJSON(filepath.Join(dir, subscriptionPlanFile), &store)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return store, err
}

func (f *fleetConsole) saveSubscriptionPlans(store subscriptionPlanStore) error {
	return fleet.WriteJSON(filepath.Join(f.dataDir, subscriptionPlanFile), store)
}

func (member subscriptionPlanMember) key() string {
	return member.NodeID + "\x1f" + member.InboundID + "\x1f" + member.ClientID
}

func (member subscriptionPlanMember) usageKey() string {
	return member.InboundID + ":" + member.ClientID
}

func (input *subscriptionPlanInput) validate() error {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || utf8.RuneCountInString(input.Name) > 80 {
		return errors.New("方案名称须为 1 至 80 个字符")
	}
	if input.ResetPeriod == "" {
		input.ResetPeriod = "never"
	}
	switch input.ResetPeriod {
	case "never", "hourly", "daily", "weekly", "monthly":
	default:
		return errors.New("流量重置周期无效")
	}
	if input.SpeedLimit < 0 || input.SpeedLimit > 100000 {
		return errors.New("出口速率须在 0 至 100000 Mbps 之间")
	}
	if input.ExpiryTime < 0 {
		return errors.New("到期时间无效")
	}
	if len(input.Members) == 0 || len(input.Members) > 200 {
		return errors.New("请选择 1 至 200 个节点")
	}
	seen := map[subscriptionPlanMember]bool{}
	for _, member := range input.Members {
		if !fleet.SafeName(member.NodeID) || member.InboundID == "" || member.ClientID == "" ||
			strings.ContainsAny(member.InboundID+member.ClientID, "\x1f") || seen[member] {
			return errors.New("节点成员无效或重复")
		}
		seen[member] = true
	}
	return nil
}

func (a *App) subscriptionPlanCatalog(store subscriptionPlanStore) []subscriptionPlanNode {
	owners := map[subscriptionPlanMember]string{}
	for _, plan := range store.Plans {
		for _, member := range plan.Members {
			owners[member] = plan.ID
		}
	}
	catalog := []subscriptionPlanNode{}
	for _, node := range a.fleet.store.Nodes() {
		if node.Revoked || node.Desired == nil || node.EffectiveAddress() == "" {
			continue
		}
		var state State
		if json.Unmarshal(node.Desired.Model, &state) != nil {
			continue
		}
		clearSubscriptionPolicy(&state)
		for _, inbound := range state.Inbounds {
			if !supportsSubscriptionPlan(inbound) {
				continue
			}
			for _, client := range inbound.Clients {
				member := subscriptionPlanMember{node.ID, inbound.ID, client.ID}
				if subscriptionProxy(inbound, client, node.EffectiveAddress()) == nil {
					continue
				}
				catalog = append(catalog, subscriptionPlanNode{
					subscriptionPlanMember: member, NodeName: node.Name, Address: node.EffectiveAddress(),
					InboundName: inbound.Name, Type: inbound.Type, Port: inbound.Port, Username: subscriptionUsername(client),
					PlanID: owners[member], SpeedLimit: supportsPlanSpeedLimit(inbound),
				})
			}
		}
	}
	sort.Slice(catalog, func(i, j int) bool {
		left, right := catalog[i], catalog[j]
		if left.NodeName != right.NodeName {
			return left.NodeName < right.NodeName
		}
		if left.InboundName != right.InboundName {
			return left.InboundName < right.InboundName
		}
		return left.Username < right.Username
	})
	return catalog
}

func (plan subscriptionPlan) expired(now time.Time) bool {
	return plan.ExpiryTime > 0 && plan.ExpiryTime <= now.UnixMilli()
}

func (plan subscriptionPlan) suspended(now time.Time) bool {
	return !plan.Enabled || plan.expired(now) || plan.TrafficLimit > 0 &&
		plan.TrafficLimit <= plan.Uploaded+plan.Downloaded+plan.LegacyCombined
}

func planURLs(settings Settings, r *http.Request, token string) (string, string) {
	host := subscriptionPublicHost(settings, r)
	if settings.SubscriptionPort != 0 {
		if hostname, _, err := net.SplitHostPort(host); err == nil {
			host = hostname
		}
		host = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(settings.SubscriptionPort))
	}
	page := subscriptionScheme(r) + "://" + host + subscriptionPlanPrefix + token
	return page, page + "/clash"
}

func (a *App) subscriptionPlanView(plan subscriptionPlan, r *http.Request) subscriptionPlanView {
	now := time.Now()
	page, clash := planURLs(a.manager.settingsSnapshot(), r, plan.Token)
	pending := map[string]bool{}
	for _, member := range plan.Members {
		if _, checked := pending[member.NodeID]; checked {
			continue
		}
		node := a.fleet.store.Node(member.NodeID)
		pending[member.NodeID] = node == nil || node.Revoked || node.Desired == nil ||
			node.Status.Revision != node.Desired.Revision || node.Status.Digest != node.Desired.Digest
	}
	count := 0
	for _, waiting := range pending {
		if waiting {
			count++
		}
	}
	return subscriptionPlanView{plan.subscriptionPlanInput, plan.ID, page, clash, plan.Uploaded, plan.Downloaded,
		plan.LegacyCombined, plan.suspended(now), plan.expired(now), count}
}

func (a *App) subscriptionPlanTime() time.Time {
	now := time.Now()
	if location, err := resolveTimeLocation(a.manager.settingsSnapshot().TimeLocation); err == nil {
		return now.In(location)
	}
	return now
}

func (a *App) handleSubscriptionPlans(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		a.handleSubscriptionPlan(w, r, "", "")
		return
	}
	f := a.fleet
	f.mu.Lock()
	store, err := f.reconcileSubscriptionPlans(a.subscriptionPlanTime())
	f.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: err.Error()})
		return
	}
	views := make([]subscriptionPlanView, 0, len(store.Plans))
	for _, plan := range store.Plans {
		views = append(views, a.subscriptionPlanView(plan, r))
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: map[string]any{"plans": views, "nodes": a.subscriptionPlanCatalog(store)}})
}

func (a *App) handleSubscriptionPlan(w http.ResponseWriter, r *http.Request, id, action string) {
	var input *subscriptionPlanInput
	switch {
	case action == "" && (id == "" && r.Method == http.MethodPost || id != "" && r.Method == http.MethodPut):
		input = new(subscriptionPlanInput)
		if err := decodeJSON(r, input); err != nil {
			writeJSON(w, http.StatusBadRequest, apiResponse{Message: a.tr("请求无效")})
			return
		}
	case id != "" && (action == "reset" && r.Method == http.MethodPost || action == "" && r.Method == http.MethodDelete):
	default:
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
		return
	}
	plan, err := a.updateSubscriptionPlan(id, action, input)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiResponse{Message: a.tr(err.Error())})
		return
	}
	if plan.ID == "" {
		writeJSON(w, http.StatusOK, apiResponse{OK: true})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: a.subscriptionPlanView(plan, r)})
}

func (a *App) updateSubscriptionPlan(id, action string, input *subscriptionPlanInput) (subscriptionPlan, error) {
	f := a.fleet
	f.mu.Lock()
	defer f.mu.Unlock()
	store, err := loadSubscriptionPlans(f.dataDir)
	if err != nil {
		return subscriptionPlan{}, err
	}
	index := slices.IndexFunc(store.Plans, func(plan subscriptionPlan) bool { return plan.ID == id })
	if id != "" && index < 0 {
		return subscriptionPlan{}, errors.New("订阅方案不存在")
	}
	if input != nil {
		if err := input.validate(); err != nil {
			return subscriptionPlan{}, err
		}
		catalog := map[subscriptionPlanMember]subscriptionPlanNode{}
		for _, node := range a.subscriptionPlanCatalog(store) {
			catalog[node.subscriptionPlanMember] = node
		}
		for _, member := range input.Members {
			node, found := catalog[member]
			if !found {
				return subscriptionPlan{}, errors.New("所选节点已移除、已吊销或无法生成 Clash 订阅")
			}
			if node.PlanID != "" && node.PlanID != id {
				return subscriptionPlan{}, errors.New("所选节点已属于其他订阅方案")
			}
			if input.SpeedLimit > 0 && !node.SpeedLimit {
				return subscriptionPlan{}, errors.New("出口限速仅适用于单用户 Hysteria2 入站")
			}
		}
	}
	now := a.subscriptionPlanTime()
	nodes := newPlanNodeLookup(f.store)
	accountPlans(&store, nodes, now)
	var plan subscriptionPlan
	switch {
	case id == "":
		token, err := randomSubscriptionToken()
		if err != nil {
			return plan, err
		}
		plan = subscriptionPlan{subscriptionPlanInput: *input, ID: fleet.ID(), Token: token, LastTrafficReset: now}
		plan.account(nodes, now)
		store.Plans = append(store.Plans, plan)
	case input != nil:
		plan = store.Plans[index]
		plan.subscriptionPlanInput = *input
		plan.account(nodes, now)
		store.Plans[index] = plan
	case action == "reset":
		plan = store.Plans[index]
		plan.reset(now)
		store.Plans[index] = plan
	default:
		store.Plans = slices.Delete(store.Plans, index, index+1)
	}
	store.rememberPolicyNodes()
	if err := f.saveSubscriptionPlans(store); err != nil {
		return subscriptionPlan{}, err
	}
	if err := f.syncSubscriptionPolicies(store, nodes, now); err != nil {
		log.Printf("subscription plan policy: %v", err)
	}
	return plan, nil
}

func newPlanNodeLookup(store *control.Store) func(string) *control.Node {
	cache := map[string]*control.Node{}
	return func(id string) *control.Node {
		node, ok := cache[id]
		if !ok {
			node = store.Node(id)
			cache[id] = node
		}
		return node
	}
}

func (plan *subscriptionPlan) reset(now time.Time) {
	plan.Uploaded, plan.Downloaded, plan.LegacyCombined = 0, 0, 0
	plan.LastTrafficReset = now
	// Keep samples from offline nodes until they report again, at which point
	// the ordinary delta accounts for their traffic since the last report.
}

func trafficDelta(current, previous uint64) uint64 {
	if current < previous {
		return current // agent's lifetime counter restarted
	}
	return current - previous
}

func (plan *subscriptionPlan) account(nodes func(string) *control.Node, now time.Time) bool {
	reset := !plan.LastTrafficReset.IsZero() && trafficResetDue(plan.ResetPeriod, 1, plan.LastTrafficReset.In(now.Location()), now)
	if reset {
		plan.reset(now)
	}
	if plan.Samples == nil {
		plan.Samples = map[string]subscriptionPlanCounters{}
	}
	changed := reset
	members := map[string]bool{}
	for _, member := range plan.Members {
		key := member.key()
		members[key] = true
		node := nodes(member.NodeID)
		if node == nil || node.Revoked {
			continue
		}
		usage, ok := node.Status.Traffic[member.usageKey()]
		if !ok {
			continue
		}
		current := subscriptionPlanCounters{
			Up: max(usage.Up, usage.AllTimeUp), Down: max(usage.Down, usage.AllTimeDown),
			Legacy: max(usage.LegacyCombined, usage.AllTimeLegacyCombined),
		}
		previous, seen := plan.Samples[key]
		if seen && !reset {
			plan.Uploaded += trafficDelta(current.Up, previous.Up)
			plan.Downloaded += trafficDelta(current.Down, previous.Down)
			plan.LegacyCombined += trafficDelta(current.Legacy, previous.Legacy)
		}
		if !seen || current != previous {
			plan.Samples[key] = current
			changed = true
		}
	}
	for key := range plan.Samples {
		if !members[key] {
			delete(plan.Samples, key)
			changed = true
		}
	}
	return changed
}

func accountPlans(store *subscriptionPlanStore, nodes func(string) *control.Node, now time.Time) bool {
	changed := false
	for index := range store.Plans {
		changed = store.Plans[index].account(nodes, now) || changed
	}
	return changed
}

func (f *fleetConsole) reconcileSubscriptionPlans(now time.Time) (subscriptionPlanStore, error) {
	store, err := loadSubscriptionPlans(f.dataDir)
	if err != nil || len(store.Plans) == 0 && len(store.PolicyNodes) == 0 {
		return store, err
	}
	nodes := newPlanNodeLookup(f.store)
	if accountPlans(&store, nodes, now) {
		if err := f.saveSubscriptionPlans(store); err != nil {
			return store, err
		}
	}
	if err := f.syncSubscriptionPolicies(store, nodes, now); err != nil {
		log.Printf("subscription plan policy: %v", err)
	}
	return store, nil
}

func (a *App) superviseSubscriptionPlans(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		a.fleet.mu.Lock()
		_, err := a.fleet.reconcileSubscriptionPlans(a.subscriptionPlanTime())
		a.fleet.mu.Unlock()
		if err != nil {
			log.Printf("subscription plan accounting: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) handleSubscriptionPlanPublic(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if a.fleet == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "GET or HEAD required", http.StatusMethodNotAllowed)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, subscriptionPlanPrefix)
	token, suffix, _ := strings.Cut(path, "/")
	if !validSubscriptionToken(token) || strings.Contains(suffix, "/") {
		http.NotFound(w, r)
		return
	}
	settings := a.manager.settingsSnapshot()
	format := subscriptionFormatPage
	switch suffix {
	case "":
	case "clash":
		format = subscriptionFormatClash
	default:
		var ok bool
		format, ok = subscriptionClientSuffixes["/"+suffix]
		if !ok || !subscriptionClientEnabled(settings, suffix) {
			http.NotFound(w, r)
			return
		}
	}
	store, err := loadSubscriptionPlans(a.fleet.dataDir)
	if err != nil {
		http.Error(w, "subscription unavailable", http.StatusServiceUnavailable)
		return
	}
	index := slices.IndexFunc(store.Plans, func(plan subscriptionPlan) bool { return plan.Token == token })
	if index < 0 {
		http.NotFound(w, r)
		return
	}
	plan := store.Plans[index]
	server := subscriptionServerHost(r)
	snapshot := a.subscriptionPlanSnapshot(plan, settings)
	page, clash := planURLs(settings, r, plan.Token)
	links := subscriptionLinks(snapshot, server)
	if len(links) == 0 {
		setSubscriptionHeaders(w, snapshot)
		switch {
		case format == subscriptionFormatClash:
			w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
			_, _ = w.Write([]byte("proxies: []\nproxy-groups: []\nrules:\n  - MATCH,REJECT\n"))
		case format == subscriptionFormatPage && wantsSubscriptionHTML(r):
			if err := renderSubscriptionPageAt(w, r, snapshot, nil, page, clash); err != nil {
				http.Error(w, "subscription unavailable", http.StatusInternalServerError)
			}
		default:
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	a.respondSubscription(w, r, snapshot, format, server,
		func() []subscriptionNode { return links },
		func(nodes []subscriptionNode) error {
			return renderSubscriptionPageAt(w, r, snapshot, nodes, page, clash)
		})
}

func (a *App) subscriptionPlanSnapshot(plan subscriptionPlan, settings Settings) subscriptionSnapshot {
	now := time.Now()
	status := "Active"
	switch {
	case plan.expired(now):
		status = "Expired"
	case plan.suspended(now):
		status = "Suspended"
	}
	snapshot := subscriptionSnapshot{Settings: settings, Username: plan.Name, Token: plan.Token, Plan: &subscriptionPlanSummary{
		Up: plan.Uploaded, Down: plan.Downloaded, Legacy: plan.LegacyCombined, Total: plan.TrafficLimit, Expiry: plan.ExpiryTime, Status: status,
	}}
	if plan.suspended(now) {
		return snapshot
	}
	nodes := make(map[string]fleetSubscriptionNode)
	for _, node := range a.fleetSubscriptionNodes() {
		nodes[node.ID] = node
	}
	for _, member := range plan.Members {
		node, ok := nodes[member.NodeID]
		if !ok || node.Address == "" || node.model.err != nil {
			continue
		}
		published := node.model.inbounds[member.InboundID]
		if published == nil || !supportsSubscriptionPlan(*published) {
			continue
		}
		inbound := *published
		inbound.Traffic = planTrafficStats(node.Traffic[inbound.ID])
		if inboundDepleted(inbound, now.UnixMilli()) {
			continue
		}
		for _, client := range inbound.Clients {
			if client.ID != member.ClientID {
				continue
			}
			usage := node.Traffic[member.usageKey()]
			client.LastOnline = usage.LastOnline
			client.Traffic = planTrafficStats(usage)
			if usage.ExpiryTime > 0 {
				client.ExpiryTime = usage.ExpiryTime
			}
			if clientDepleted(client, now.UnixMilli()) {
				break
			}
			inbound.Notes = fmt.Sprintf("%s / %s", node.Name, valueOr(inbound.Notes, inbound.Name))
			if plan.SpeedLimit > 0 {
				// The client advertises its receive rate for the server's egress cap.
				inbound.Hysteria.Up, inbound.Hysteria.Down = inbound.Hysteria.Down, inbound.Hysteria.Up
			}
			snapshot.Clients = append(snapshot.Clients, subscriptionClient{Inbound: inbound, Client: client, Server: node.Address, NodeStatus: node.subscriptionStatus()})
			break
		}
	}
	return snapshot
}

func planTrafficStats(usage fleet.Usage) TrafficStats {
	return TrafficStats{Up: usage.Up, Down: usage.Down, LegacyCombined: usage.LegacyCombined}
}
