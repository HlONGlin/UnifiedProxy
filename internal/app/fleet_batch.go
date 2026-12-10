package app

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

func (a *App) handleFleetBatch(w http.ResponseWriter, r *http.Request) {
	f := a.fleet
	if r.Method == "GET" {
		writeJSON(w, 200, apiResponse{OK: true, Data: f.store.Rollouts()})
		return
	}
	if r.Method != "POST" {
		writeJSON(w, 405, apiResponse{})
		return
	}
	var p struct {
		Nodes      []string        `json:"nodes"`
		Action     string          `json:"action"`
		Kind       string          `json:"kind"`
		Payload    json.RawMessage `json:"payload"`
		Inbound    Inbound         `json:"inbound"`
		Username   string          `json:"username"`
		Total      uint64          `json:"total"`
		ExpiryTime int64           `json:"expiryTime"`
		Preview    bool            `json:"preview,omitempty"`
		Base       string          `json:"base,omitempty"`
	}
	if err := decodeJSON(r, &p); err != nil {
		writeJSON(w, 400, apiResponse{Message: err.Error()})
		return
	}
	if len(p.Nodes) == 0 || len(p.Nodes) > 500 {
		writeJSON(w, 400, apiResponse{Message: "select 1-500 nodes"})
		return
	}
	if p.Action == "task" {
		if p.Preview || p.Base != "" {
			writeJSON(w, 400, apiResponse{Message: "review is available for configuration batches"})
			return
		}
		rollout, err := f.store.Rollout(p.Nodes, p.Kind, p.Payload)
		if err != nil {
			writeJSON(w, 400, apiResponse{Message: err.Error()})
			return
		}
		writeJSON(w, 202, apiResponse{OK: true, Data: rollout})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	type planned struct {
		id      string
		manager *CoreManager
		before  State
		state   State
		desired fleet.DesiredState
	}
	type target struct {
		NodeID          string `json:"nodeId"`
		Online          bool   `json:"online"`
		AffectedClients int    `json:"affectedClients"`
	}
	plans := make([]planned, 0, len(p.Nodes))
	targets := make([]target, 0, len(p.Nodes))
	base, preview := p.Base, p.Preview
	p.Base, p.Preview = "", false
	settings, _ := json.Marshal(p)
	review := sha256.New()
	review.Write(settings)
	var defaults State
	if p.Action == "defaults" {
		a.manager.mu.Lock()
		defaults = copyState(a.manager.state)
		a.manager.mu.Unlock()
	}
	seen := map[string]bool{}
	for _, id := range p.Nodes {
		if seen[id] {
			writeJSON(w, 400, apiResponse{Message: "duplicate node"})
			return
		}
		seen[id] = true
		editor, err := f.editor(id)
		if err != nil {
			writeJSON(w, 400, apiResponse{Message: err.Error()})
			return
		}
		editor.manager.mu.Lock()
		before := copyState(editor.manager.state)
		editor.manager.mu.Unlock()
		state := copyState(before)
		node := f.store.Node(id)
		if node == nil || node.Revoked {
			writeJSON(w, 400, apiResponse{Message: "unknown or revoked node"})
			return
		}
		entry := target{NodeID: id, Online: node.Online(time.Now())}
		switch p.Action {
		case "inbound":
			in := p.Inbound
			in.ID = fleet.ID()[:12]
			in.Clients = slices.Clone(in.Clients)
			clearSyncCounters(&in)
			for j := range in.Clients {
				in.Clients[j].ID = fleet.ID()[:12]
			}
			if _, err := editor.manager.stageInboundLocked(&state, in); err != nil {
				a.writeDraftResult(w, nil, fmt.Errorf("%s: %w", node.Name, err))
				return
			}
		case "quota":
			if p.Username == "" {
				writeJSON(w, 400, apiResponse{Message: "username is required"})
				return
			}
			for i := range state.Inbounds {
				for j := range state.Inbounds[i].Clients {
					client := &state.Inbounds[i].Clients[j]
					if subscriptionUsername(*client) == p.Username {
						client.Total = p.Total
						client.ExpiryTime = p.ExpiryTime
						entry.AffectedClients++
					}
				}
			}
		case "defaults":
			state.Outbounds = defaults.Outbounds
			state.RoutingRules = defaults.RoutingRules
			state.MihomoBasics = defaults.MihomoBasics
			state.WARP = defaults.WARP
			state.Settings.AllowLAN = defaults.Settings.AllowLAN
			state.Settings.Mode = defaults.Settings.Mode
			state.Settings.LogLevel = defaults.Settings.LogLevel
		default:
			writeJSON(w, 400, apiResponse{Message: "unknown batch action"})
			return
		}
		desired, err := f.prepareDesired(id, state, nil)
		if err != nil {
			a.writeDraftResult(w, nil, fmt.Errorf("%s: %w", node.Name, err))
			return
		}
		fmt.Fprintf(review, "\n%s %s", id, configDraftRevision(before))
		if node.Desired != nil {
			fmt.Fprintf(review, " %d %s", node.Desired.Revision, node.Desired.Digest)
		}
		// New inbound IDs are assigned each time the form is staged. Its
		// submitted fields are already included in the hash above.
		if p.Action != "inbound" {
			digest, err := desired.ContentDigest()
			if err != nil {
				a.writeDraftResult(w, nil, err)
				return
			}
			fmt.Fprintf(review, " %s", digest)
		}
		targets = append(targets, entry)
		plans = append(plans, planned{id, editor.manager, before, state, desired})
	}
	revision := fmt.Sprintf("%x", review.Sum(nil))
	if preview {
		writeJSON(w, 200, apiResponse{OK: true, Data: map[string]any{"base": revision, "nodes": targets}})
		return
	}
	if base != "" && base != revision {
		a.writeDraftResult(w, nil, errConfigDraftConflict)
		return
	}
	results := []map[string]any{}
	for _, plan := range plans {
		plan.manager.mu.Lock()
		desired, err := f.publishDraftLocked(r.Context(), plan.id, plan.manager, plan.before, plan.state, plan.desired)
		plan.manager.mu.Unlock()
		if err != nil {
			results = append(results, map[string]any{"nodeId": plan.id, "error": err.Error()})
		} else {
			results = append(results, map[string]any{"nodeId": plan.id, "revision": desired.Revision})
		}
	}
	if err := a.refreshFleetSubscriptions(); err != nil {
		writeJSON(w, 500, apiResponse{Message: err.Error(), Data: results})
		return
	}
	writeJSON(w, 200, apiResponse{OK: true, Data: results})
}
