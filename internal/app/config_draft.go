package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hlonglin/unifiedproxy/internal/control"
	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

type configDraft struct {
	Base          string                 `json:"base,omitempty"`
	RetryRevision uint64                 `json:"retryRevision,omitempty"`
	Changes       []configDraftChange    `json:"changes,omitempty"`
	Mihomo        *mihomoSettingsPayload `json:"mihomo,omitempty"`
	Route         *routeSimInput         `json:"route,omitempty"`
}

type configDraftChange struct {
	Kind      string   `json:"kind"`
	Inbound   *Inbound `json:"inbound,omitempty"`
	InboundID string   `json:"inboundId,omitempty"`
	Client    *Client  `json:"client,omitempty"`
	ClientID  string   `json:"clientId,omitempty"`
	Enabled   bool     `json:"enabled,omitempty"`
}

type configDraftView struct {
	Before      string `json:"before"`
	Config      string `json:"config"`
	BeforeModel string `json:"beforeModel"`
	Model       string `json:"model"`
}

var errConfigDraftConflict = errors.New("configuration changed since this draft was opened")

func configDraftModel(state State) any {
	inbounds := slices.Clone(state.Inbounds)
	for i := range inbounds {
		in := &inbounds[i]
		in.Clients = slices.Clone(in.Clients)
		for j := range in.Clients {
			if in.Clients[j].ExpireAfterDays > 0 {
				in.Clients[j].ExpiryTime = 0
			}
		}
		clearSyncCounters(in)
	}
	return struct {
		Inbounds  []Inbound           `json:"inbounds"`
		Basics    MihomoBasics        `json:"basics"`
		Outbounds []MihomoOutbound    `json:"outbounds"`
		Rules     []MihomoRoutingRule `json:"rules"`
	}{inbounds, effectiveMihomoBasics(state), state.Outbounds, state.RoutingRules}
}

func configDraftRevision(state State) string {
	model, _ := json.Marshal(configDraftModel(state))
	return fmt.Sprintf("%x", sha256.Sum256(model))
}

func (m *CoreManager) stageConfigDraftLocked(input configDraft) (State, error) {
	if input.Base != "" && input.Base != configDraftRevision(m.state) {
		return State{}, errConfigDraftConflict
	}
	state := copyState(m.state)
	for _, change := range input.Changes {
		if err := m.stageConfigChangeLocked(&state, change); err != nil {
			return State{}, err
		}
	}
	if draft := input.Mihomo; draft != nil {
		outbounds, err := normalizeMihomoOutbounds(draft.Outbounds)
		if err != nil {
			return State{}, err
		}
		rules, err := normalizeMihomoRoutingRules(draft.RoutingRules, outbounds)
		if err != nil {
			return State{}, err
		}
		if err := stageMihomoSettings(&state, draft.Basics, outbounds, rules); err != nil {
			return State{}, err
		}
	}
	return state, nil
}

func (m *CoreManager) stageConfigChangeLocked(state *State, change configDraftChange) error {
	switch change.Kind {
	case "inbound":
		if change.Inbound != nil && change.Inbound.ID != "" {
			_, err := m.stageInboundLocked(state, *change.Inbound)
			return err
		}
	case "client":
		if change.Client != nil && change.Client.ID != "" {
			return stageClient(state, change.InboundID, *change.Client)
		}
	case "delete-client":
		return stageClientDeletion(state, change.InboundID, change.ClientID)
	case "delete-inbound", "enable-inbound":
		index := slices.IndexFunc(state.Inbounds, func(in Inbound) bool { return in.ID == change.InboundID })
		if index < 0 {
			return fmt.Errorf("入口不存在")
		}
		if change.Kind == "delete-inbound" {
			state.Inbounds = slices.Delete(state.Inbounds, index, index+1)
			return nil
		}
		in := state.Inbounds[index]
		in.Enabled = change.Enabled
		_, err := m.stageInboundLocked(state, in)
		return err
	}
	return errors.New("invalid draft change")
}

func readConfigDraft(r *http.Request) (configDraft, string, error) {
	var input configDraft
	action := r.URL.Query().Get("action")
	if action != "preview" && action != "validate" && action != "apply" && action != "route" {
		return input, action, errors.New("invalid draft action")
	}
	if err := decodeJSON(r, &input); err != nil {
		return input, action, fmt.Errorf("invalid configuration draft: %w", err)
	}
	hasEdits := len(input.Changes) > 0 || input.Mihomo != nil
	if input.RetryRevision != 0 && (action != "apply" || hasEdits) {
		return input, action, errors.New("invalid configuration draft retry")
	}
	if action == "apply" && (input.Base == "" || (!hasEdits && input.RetryRevision == 0)) {
		return input, action, errors.New("configuration draft is empty")
	}
	return input, action, nil
}

func (a *App) handleConfigDraft(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{})
		return
	}
	input, action, err := readConfigDraft(r)
	if err != nil {
		a.writeDraftResult(w, nil, err)
		return
	}
	if action != "apply" {
		data, err := a.manager.inspectConfigDraft(r.Context(), input, action)
		a.writeDraftResult(w, data, err)
		return
	}
	if input.RetryRevision != 0 {
		a.writeDraftResult(w, nil, errors.New("invalid configuration draft retry"))
		return
	}
	if a.nodeRuntime != nil {
		a.nodeRuntime.mu.Lock()
		defer a.nodeRuntime.mu.Unlock()
		if a.managedAgentAttached() && !a.localUnmanagedDraft(input) {
			writeJSON(w, http.StatusConflict, apiResponse{Message: managedNodeReadOnly})
			return
		}
	} else if a.standalone != nil {
		a.standalone.runtime.mu.Lock()
		defer a.standalone.runtime.mu.Unlock()
	}
	err = a.manager.applyConfigDraft(r.Context(), input)
	a.writeDraftResult(w, nil, err)
}

func (a *App) writeDraftResult(w http.ResponseWriter, data any, err error) {
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errConfigDraftConflict) || errors.Is(err, control.ErrDesiredRevisionChanged) {
			status = http.StatusConflict
		}
		writeJSON(w, status, apiResponse{Message: a.tr(err.Error())})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: data})
}

// The control console holds its fleet lock while editing and publishing a
// workspace. A validation task uses the same policy projection as publication.
func (a *App) handleRemoteConfigDraft(w http.ResponseWriter, r *http.Request, id string, m *CoreManager) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{})
		return
	}
	input, action, err := readConfigDraft(r)
	if err != nil {
		a.writeDraftResult(w, nil, err)
		return
	}
	if action == "preview" || action == "route" {
		result, err := m.inspectConfigDraft(r.Context(), input, action)
		a.writeDraftResult(w, result, err)
		return
	}
	f := a.fleet
	m.mu.Lock()
	defer m.mu.Unlock()
	if input.RetryRevision != 0 {
		if input.Base != configDraftRevision(m.state) {
			a.writeDraftResult(w, nil, errConfigDraftConflict)
			return
		}
		published, err := f.store.RetryDesired(id, input.RetryRevision)
		if err != nil {
			a.writeDraftResult(w, nil, err)
			return
		}
		a.writeDraftResult(w, remoteConfigDraftApplyData(f, id, configDraftRevision(m.state), published), nil)
		return
	}
	before := m.state
	state, err := m.stageConfigDraftLocked(input)
	if err != nil {
		a.writeDraftResult(w, nil, err)
		return
	}
	desired, err := f.prepareDesired(id, state, nil)
	if err != nil {
		a.writeDraftResult(w, nil, err)
		return
	}
	if action == "validate" {
		node := f.store.Node(id)
		if !node.Online(time.Now()) || !fleet.Supports(node.Status.Capabilities, "validate-state") {
			a.writeDraftResult(w, nil, errors.New("需要在线且支持草稿校验的子服务器"))
			return
		}
		desired.NodeID, desired.Revision, desired.Metering = id, 1, "agent"
		desired.Digest, err = desired.ContentDigest()
		if err != nil {
			a.writeDraftResult(w, nil, err)
			return
		}
		payload, _ := json.Marshal(desired)
		task, err := f.store.Enqueue(id, "validate-state", fleet.ID(), payload, 5*time.Minute)
		a.writeDraftResult(w, map[string]any{"fleetTask": task}, err)
		return
	}
	published, err := f.publishDraftLocked(r.Context(), id, m, before, state, desired)
	if err != nil {
		a.writeDraftResult(w, nil, err)
		return
	}
	a.writeDraftResult(w, remoteConfigDraftApplyData(f, id, configDraftRevision(m.state), published), nil)
	if err := a.refreshFleetSubscriptions(); err != nil {
		log.Printf("refresh fleet subscriptions after publishing configuration: %v", err)
	}
}

func (f *fleetConsole) publishDraftLocked(ctx context.Context, id string, m *CoreManager, before, state State, desired fleet.DesiredState) (*fleet.DesiredState, error) {
	config, err := renderStateConfig(state)
	if err != nil {
		return nil, err
	}
	if err := m.saveDraftFilesLocked(ctx, before, state, config); err != nil {
		return nil, err
	}
	published, err := f.store.SetDesired(id, desired)
	if err == nil {
		return published, nil
	}
	previous, restoreErr := renderStateConfig(before)
	if restoreErr == nil {
		restoreErr = m.saveDraftFilesLocked(ctx, state, before, previous)
	}
	return nil, errors.Join(err, restoreErr)
}

func remoteConfigDraftApplyData(f *fleetConsole, id, revision string, desired *fleet.DesiredState) map[string]any {
	node := f.store.Node(id)
	return map[string]any{
		"fleetTask":       f.policyTask(id, desired),
		"revision":        revision,
		"desiredRevision": desired.Revision,
		"online":          node != nil && node.Online(time.Now()),
	}
}

func (m *CoreManager) inspectConfigDraft(ctx context.Context, input configDraft, action string) (any, error) {
	m.mu.Lock()
	before := copyState(m.state)
	state, err := m.stageConfigDraftLocked(input)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if action == "route" {
		return simulateMihomoRoute(state, input.Route)
	}
	now := time.Now().UnixMilli()
	config, err := renderStateConfigAt(state, now)
	if err != nil {
		return nil, err
	}
	if action == "validate" {
		return nil, m.validateDraftYAML(ctx, state.Settings.CorePath, config)
	}
	current, err := renderStateConfigAt(before, now)
	if err != nil {
		// A draft can repair an existing configuration which no longer renders.
		current, _ = os.ReadFile(filepath.Join(m.dataDir, "config.yaml"))
	}
	beforeModel, _ := json.MarshalIndent(configDraftModel(before), "", "  ")
	model, _ := json.MarshalIndent(configDraftModel(state), "", "  ")
	return configDraftView{string(current), string(config), string(beforeModel), string(model)}, nil
}

func (m *CoreManager) validateDraftYAML(ctx context.Context, core string, config []byte) error {
	if strings.TrimSpace(core) == "" {
		return errors.New("请先设置 Mihomo 核心路径")
	}
	if _, err := os.Stat(core); err != nil {
		return fmt.Errorf("找不到 Mihomo 核心: %s", core)
	}
	file, err := os.CreateTemp(m.dataDir, ".config-draft-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(config)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, core, "-d", m.dataDir, "-t", "-f", file.Name())
	cmd.Dir = m.dataDir
	if output, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("Mihomo 配置测试失败: %s", strings.TrimSpace(string(output)))
	}
	return nil
}

func (m *CoreManager) applyConfigDraft(ctx context.Context, input configDraft) error {
	m.coreMu.Lock()
	defer m.coreMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.adoptExternalSettingsLocked(filepath.Join(m.dataDir, stateFileName))
	before := m.state
	next, err := m.stageConfigDraftLocked(input)
	if err != nil {
		return err
	}
	active := make(map[string]Inbound)
	config, err := renderStateConfigForCore(next, time.Now().UnixMilli(), active)
	if err != nil {
		return err
	}
	if err = m.validateDraftYAML(ctx, next.Settings.CorePath, config); err != nil {
		return err
	}
	running := m.runningLocked() && !m.remote
	if running && (len(wgOnly(before).Inbounds) > 0 || len(wgOnly(next).Inbounds) > 0) {
		// Prevent a traffic snapshot being overwritten by the staged state while
		// the manager lock is released for socket operations.
		wasApplying := m.fleetApplying
		m.fleetApplying = true
		defer func() { m.fleetApplying = wasApplying }()

		wg := m.ensureWGLocked()
		prior, desired := wgOnly(before), wgOnly(next)
		m.mu.Unlock()
		err = wg.Apply(desired)
		m.mu.Lock()
		if err != nil || !m.runningLocked() {
			alive := m.runningLocked()
			m.mu.Unlock()
			if alive {
				err = errors.Join(err, wg.Apply(prior))
			} else {
				wg.StopAll()
				err = errors.New("Mihomo exited during apply")
			}
			m.mu.Lock()
			return err
		}
	}
	if err = m.saveDraftFilesLocked(ctx, before, next, config); err != nil {
		if running && m.wg != nil {
			prior := wgOnly(before)
			wg := m.wg
			m.mu.Unlock()
			err = errors.Join(err, wg.Apply(prior))
			m.mu.Lock()
		}
		return err
	}
	if m.runningLocked() {
		m.coreInbounds = active
	}
	m.initializeEnforcedClientsLocked()
	m.applyMihomoLogSettingsLocked()
	go m.syncVPNGateTasks()
	return nil
}

func (m *CoreManager) setDraftStateLocked(next State) error {
	m.state = next
	if err := m.ensureSubscriptionTokensLocked(allStateClients(next.Inbounds)); err != nil {
		return err
	}
	m.pruneSubscriptionTokensLocked(next.Inbounds)
	return m.saveLocked()
}

func (m *CoreManager) saveDraftFilesLocked(ctx context.Context, before, next State, config []byte) error {
	path := filepath.Join(m.dataDir, "config.yaml")
	previous, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = writeFileDurable(path, config, 0600); err != nil {
		return err
	}
	running := !m.remote && m.runningLocked()
	body, _ := json.Marshal(map[string]string{"path": path})
	rollback := func(cause error) error {
		m.state = before
		var restoreErr error
		if previous == nil {
			restoreErr = os.Remove(path)
		} else {
			restoreErr = writeFileDurable(path, previous, 0600)
		}
		if restoreErr == nil && running && previous != nil {
			restoreErr = mihomoHTTP(context.Background(), before.Settings, http.MethodPut, "/configs?force=true", body)
		}
		return errors.Join(cause, restoreErr)
	}
	if running {
		if err := mihomoHTTP(ctx, next.Settings, http.MethodPut, "/configs?force=true", body); err != nil {
			return rollback(err)
		}
	}
	if err = m.setDraftStateLocked(next); err != nil {
		return rollback(err)
	}
	return nil
}
