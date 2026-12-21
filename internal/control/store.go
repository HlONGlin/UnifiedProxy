// Package control implements the fleet registry and durable task queue.
package control

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

type Node struct {
	ID                  string              `json:"id"`
	Name                string              `json:"name"`
	Address             string              `json:"address"`
	SeenIP              string              `json:"seenIP,omitempty"`
	PublicKey           string              `json:"publicKey,omitempty"`
	EncryptionPublicKey string              `json:"encryptionPublicKey,omitempty"`
	CreatedAt           time.Time           `json:"createdAt"`
	LastSeen            time.Time           `json:"lastSeen"`
	LatencyMS           int64               `json:"latencyMs,omitempty"`
	Revoked             bool                `json:"revoked"`
	NeedsUpgrade        bool                `json:"needsUpgrade"`
	Status              fleet.Status        `json:"status"`
	Desired             *fleet.DesiredState `json:"desired,omitempty"`
}

func (n *Node) EffectiveAddress() string {
	if n.Address != "" {
		return n.Address
	}
	return n.SeenIP
}

func (n *Node) Online(now time.Time) bool {
	return !n.Revoked && !n.LastSeen.IsZero() && now.Sub(n.LastSeen) < fleet.HeartbeatTimeout
}

func (n *Node) AddressSource() string {
	if n.Address != "" {
		return "manual"
	}
	if n.SeenIP != "" {
		return "auto"
	}
	return "pending"
}

type Token struct {
	Hash      string    `json:"hash"`
	NodeID    string    `json:"nodeId,omitempty"`
	Name      string    `json:"name"`
	ExpiresAt time.Time `json:"expiresAt"`
}
type diskState struct {
	Rollouts map[string]*Rollout    `json:"rollouts,omitempty"`
	Format   int                    `json:"format"`
	Nodes    map[string]*Node       `json:"nodes"`
	Tasks    map[string]*fleet.Task `json:"tasks"`
	Tokens   map[string]Token       `json:"tokens"`
}
type Store struct {
	mu         sync.RWMutex
	path       string
	disk       diskState
	wake       chan struct{}
	Identity   fleet.Identity
	dirty      bool
	lastFlush  time.Time
	flushEvery time.Duration
}

const defaultTelemetryFlushInterval = 25 * time.Second

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	id, err := fleet.LoadIdentityWithLegacy(filepath.Join(dir, "control-identity.json"), filepath.Join(dir, "multi-control.json"))
	if err != nil {
		return nil, err
	}
	s := &Store{
		path:       filepath.Join(dir, "fleet.json"),
		Identity:   id,
		wake:       make(chan struct{}),
		lastFlush:  time.Now(),
		flushEvery: defaultTelemetryFlushInterval,
	}
	err = fleet.ReadJSON(s.path, &s.disk)
	if errors.Is(err, os.ErrNotExist) {
		s.disk = diskState{Format: 1, Nodes: map[string]*Node{}, Tasks: map[string]*fleet.Task{}, Tokens: map[string]Token{}}
		err = s.persistLocked(s.disk)
	}
	if err != nil {
		return nil, err
	}
	if err := validateDiskState(s.disk); err != nil {
		return nil, err
	}
	if s.disk.Rollouts == nil {
		s.disk.Rollouts = map[string]*Rollout{}
	}
	if compactTasksLocked(&s.disk) {
		s.dirty = true
	}
	return s, nil
}

func cloneRaw(b json.RawMessage) json.RawMessage {
	if b == nil {
		return nil
	}
	out := make(json.RawMessage, len(b))
	copy(out, b)
	return out
}

func cloneDesiredState(src *fleet.DesiredState) *fleet.DesiredState {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Model = cloneRaw(src.Model)
	cp.Certificates = slices.Clone(src.Certificates)
	cp.Sidecars = slices.Clone(src.Sidecars)
	return &cp
}

func cloneStatus(src fleet.Status) fleet.Status {
	cp := src
	cp.Capabilities = slices.Clone(src.Capabilities)
	cp.Traffic = maps.Clone(src.Traffic)
	cp.Details = cloneRaw(src.Details)
	return cp
}

// slimStatusDetails strips ephemeral high-volume runtime payloads (logs,
// connections, cpuHistory, etc.) while keeping small metadata used by the
// fleet console (certificate inventory and Cloudflare credential profiles).
func slimStatusDetails(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var all map[string]json.RawMessage
	if json.Unmarshal(raw, &all) != nil || len(all) == 0 {
		return nil
	}
	kept := make(map[string]json.RawMessage, 3)
	for _, key := range []string{"cloudflareCredentials", "cloudflareCredentialsConfigured", "managedCertificates"} {
		if v, ok := all[key]; ok {
			kept[key] = v
		}
	}
	if len(kept) == 0 {
		return nil
	}
	b, err := json.Marshal(kept)
	if err != nil {
		return nil
	}
	return b
}

func cloneNode(src *Node) *Node {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Status = cloneStatus(src.Status)
	cp.Desired = cloneDesiredState(src.Desired)
	return &cp
}

func cloneNodeSummary(src *Node) *Node {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Status = fleet.Status{
		PublicIP:            src.Status.PublicIP,
		Version:             src.Status.Version,
		Protocol:            src.Status.Protocol,
		Capabilities:        slices.Clone(src.Status.Capabilities),
		OS:                  src.Status.OS,
		Arch:                src.Status.Arch,
		Running:             src.Status.Running,
		Revision:            src.Status.Revision,
		Digest:              src.Status.Digest,
		EncryptionPublicKey: src.Status.EncryptionPublicKey,
		Traffic:             maps.Clone(src.Status.Traffic),
		Details:             slimStatusDetails(src.Status.Details),
		Error:               src.Status.Error,
	}
	if src.Desired != nil {
		cp.Desired = &fleet.DesiredState{
			NodeID:   src.Desired.NodeID,
			Revision: src.Desired.Revision,
			Digest:   src.Desired.Digest,
			Metering: src.Desired.Metering,
		}
	}
	return &cp
}

func cloneResult(src *fleet.Result) *fleet.Result {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Data = cloneRaw(src.Data)
	return &cp
}

func cloneTask(src *fleet.Task) *fleet.Task {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Payload = cloneRaw(src.Payload)
	cp.Result = cloneResult(src.Result)
	return &cp
}

func cloneTaskSummary(src *fleet.Task, omitLargePayloads bool) *fleet.Task {
	if src == nil {
		return nil
	}
	cp := *src
	if cp.Encrypted || (omitLargePayloads && cp.Kind == "apply-state") {
		cp.Payload = nil
	} else {
		cp.Payload = cloneRaw(src.Payload)
	}
	cp.Result = cloneResult(src.Result)
	return &cp
}

func cloneRollout(src *Rollout) *Rollout {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Nodes = slices.Clone(src.Nodes)
	cp.Tasks = slices.Clone(src.Tasks)
	cp.Payload = cloneRaw(src.Payload)
	return &cp
}

func cloneDiskState(src diskState) diskState {
	out := diskState{
		Format:   src.Format,
		Nodes:    make(map[string]*Node, len(src.Nodes)),
		Tasks:    make(map[string]*fleet.Task, len(src.Tasks)),
		Tokens:   maps.Clone(src.Tokens),
		Rollouts: make(map[string]*Rollout, len(src.Rollouts)),
	}
	if out.Tokens == nil {
		out.Tokens = map[string]Token{}
	}
	for k, n := range src.Nodes {
		out.Nodes[k] = cloneNode(n)
	}
	for k, t := range src.Tasks {
		out.Tasks[k] = cloneTask(t)
	}
	for k, r := range src.Rollouts {
		out.Rollouts[k] = cloneRollout(r)
	}
	return out
}

// compactTasksLocked drops obsolete large apply-state payloads and caps
// retained terminal task history so fleet.json stays lean on low-spec hosts.
func compactTasksLocked(d *diskState) bool {
	changed := false
	retained := map[string]bool{}
	for _, rollout := range d.Rollouts {
		if rollout.Status == "canary" || rollout.Status == "running" {
			for _, taskID := range rollout.Tasks {
				retained[taskID] = true
			}
		}
	}
	var terminal []*fleet.Task
	for _, task := range d.Tasks {
		if task.Status == "pending" || task.Status == "leased" {
			continue
		}
		if task.Kind == "apply-state" && len(task.Payload) > 0 {
			n := d.Nodes[task.NodeID]
			keepPayload := false
			if n != nil && n.Desired != nil && !(n.Status.Revision == n.Desired.Revision && n.Status.Digest == n.Desired.Digest) {
				if task.Status == "failed" || task.Status == "success" || task.Status == "unsupported" {
					var desired fleet.DesiredState
					if json.Unmarshal(task.Payload, &desired) == nil && desired.Revision == n.Desired.Revision && desired.Digest == n.Desired.Digest {
						keepPayload = true
					}
				}
			}
			if !keepPayload {
				task.Payload = nil
				changed = true
			}
		}
		if !retained[task.ID] {
			terminal = append(terminal, task)
		}
	}
	const maxTerminalTasks = 300
	if len(terminal) > maxTerminalTasks {
		sort.Slice(terminal, func(i, j int) bool { return terminal[i].CreatedAt.Before(terminal[j].CreatedAt) })
		for _, task := range terminal[:len(terminal)-maxTerminalTasks] {
			delete(d.Tasks, task.ID)
			changed = true
		}
	}
	return changed
}

func (s *Store) persistLocked(next diskState) error {
	diskCopy := diskState{
		Format:   next.Format,
		Nodes:    make(map[string]*Node, len(next.Nodes)),
		Tasks:    next.Tasks,
		Tokens:   next.Tokens,
		Rollouts: next.Rollouts,
	}
	for id, n := range next.Nodes {
		if n == nil {
			continue
		}
		cp := *n
		cp.Status.Details = slimStatusDetails(n.Status.Details)
		diskCopy.Nodes[id] = &cp
	}
	serialized, err := json.Marshal(diskCopy)
	if err != nil {
		return err
	}
	if len(serialized) > 64<<20 {
		return errors.New("fleet state exceeds 64 MiB limit; export and prune completed tasks")
	}
	if err := fleet.WriteFile(s.path, serialized, 0600); err != nil {
		return err
	}
	s.dirty = false
	s.lastFlush = time.Now()
	return nil
}

func (s *Store) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dirty {
		return nil
	}
	return s.persistLocked(s.disk)
}

func (s *Store) change(fn func(*diskState) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changeLocked(fn)
}

func (s *Store) changeLocked(fn func(*diskState) error) error {
	next := cloneDiskState(s.disk)
	if err := fn(&next); err != nil {
		return err
	}
	if err := s.persistLocked(next); err != nil {
		return err
	}
	s.disk = next
	return nil
}
func (s *Store) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.wake)
	s.wake = make(chan struct{})
}

func tokenHash(t string) string { h := sha256.Sum256([]byte(t)); return hex.EncodeToString(h[:]) }
func (s *Store) IssueToken(name, nodeID string) (string, error) {
	token := fleet.ID() + fleet.ID()
	err := s.change(func(d *diskState) error {
		if len(name) > 200 {
			return errors.New("node name too long")
		}
		if nodeID != "" && d.Nodes[nodeID] == nil {
			return errors.New("unknown target node")
		}
		if nodeID != "" && d.Nodes[nodeID].Revoked {
			return errors.New("node access is revoked; restore access before issuing an enrollment token")
		}
		for k, v := range d.Tokens {
			if time.Now().After(v.ExpiresAt) {
				delete(d.Tokens, k)
			}
		}
		if len(d.Tokens) >= 1000 {
			return errors.New("too many enrollment tokens")
		}
		h := tokenHash(token)
		d.Tokens[h] = Token{Hash: h, Name: name, NodeID: nodeID, ExpiresAt: time.Now().Add(15 * time.Minute)}
		return nil
	})
	return token, err
}
func (s *Store) RevokeToken(token string) error {
	return s.change(func(d *diskState) error {
		delete(d.Tokens, tokenHash(token))
		return nil
	})
}

// Restore clears the administrative access block without changing the node
// identity or its desired configuration. The existing node identity can
// reconnect after restoration.
func (s *Store) RestoreNode(id string) error {
	err := s.change(func(d *diskState) error {
		n := d.Nodes[id]
		if n == nil {
			return errors.New("unknown node")
		}
		n.Revoked = false
		return nil
	})
	if err == nil {
		s.notify()
	}
	return err
}

func (s *Store) Enroll(e fleet.Enrollment) (*Node, error) {
	pub, err := base64.StdEncoding.DecodeString(e.PublicKey)
	if err != nil || len(pub) != 32 {
		return nil, errors.New("invalid node public key")
	}
	if e.EncryptionPublicKey != "" {
		if err := fleet.ValidateEncryptionPublicKey(e.EncryptionPublicKey); err != nil {
			return nil, err
		}
	}
	var out *Node
	err = s.change(func(d *diskState) error {
		h := tokenHash(e.Token)
		t, ok := d.Tokens[h]
		if !ok || time.Now().After(t.ExpiresAt) {
			return errors.New("expired or consumed enrollment token")
		}
		for _, n := range d.Nodes {
			if n.PublicKey == e.PublicKey && n.ID != t.NodeID {
				return errors.New("identity already enrolled; issue a rebind token for the existing node")
			}
		}
		id := t.NodeID
		if id == "" {
			id = fleet.ID()
			d.Nodes[id] = &Node{ID: id, Name: t.Name, CreatedAt: time.Now().UTC()}
		}
		n := d.Nodes[id]
		if n == nil {
			return errors.New("target node no longer exists")
		}
		if n.PublicKey != e.PublicKey {
			n.Status = fleet.Status{}
			n.EncryptionPublicKey = ""
			n.LastSeen = time.Time{}
			n.SeenIP = ""
			for _, task := range d.Tasks {
				if task.NodeID == id && (task.Status == "pending" || task.Status == "leased") {
					task.Status = "cancelled"
				}
			}
		}
		n.PublicKey = e.PublicKey
		if e.EncryptionPublicKey != "" {
			if n.EncryptionPublicKey != e.EncryptionPublicKey {
				cancelEncryptedTasksForNode(d, id)
			}
			n.EncryptionPublicKey = e.EncryptionPublicKey
			n.Status.EncryptionPublicKey = e.EncryptionPublicKey
		}
		n.Revoked = false
		if n.Name == "" {
			n.Name = e.Name
		}
		if n.Name == "" {
			n.Name = id[:12]
		}
		delete(d.Tokens, h)
		out = cloneNode(n)
		return nil
	})
	if err == nil {
		s.notify()
	}
	return out, err
}
func (s *Store) AddNode(name, address string) (*Node, error) {
	if len(name) > 200 || len(address) > 500 {
		return nil, errors.New("node metadata too long")
	}
	n := &Node{ID: fleet.ID(), Name: name, Address: address, CreatedAt: time.Now().UTC()}
	err := s.change(func(d *diskState) error { d.Nodes[n.ID] = cloneNode(n); return nil })
	return n, err
}
func (s *Store) UpdateNode(id, name, address string) error {
	return s.change(func(d *diskState) error {
		n := d.Nodes[id]
		if n == nil {
			return errors.New("unknown node")
		}
		if len(name) > 200 || len(address) > 500 {
			return errors.New("node metadata too long")
		}
		n.Name = name
		n.Address = address
		return nil
	})
}
func (s *Store) Revoke(id string) error {
	err := s.change(func(d *diskState) error {
		n := d.Nodes[id]
		if n == nil {
			return errors.New("unknown node")
		}
		n.Revoked = true
		for _, t := range d.Tasks {
			if t.NodeID == id && (t.Status == "pending" || t.Status == "leased") {
				t.Status = "cancelled"
			}
		}
		return nil
	})
	if err == nil {
		s.notify()
	}
	return err
}

// DeleteRevokedNodes permanently removes revoked node records and their
// node-scoped credentials and tasks. Active rollout history is marked failed
// and adjusted so the remaining store stays valid after deletion.
func (s *Store) DeleteRevokedNodes(ids []string) error { return s.deleteNodes(ids, false) }

// CancelImport only removes unregistered records created by the current legacy import.
func (s *Store) CancelImport(ids []string) error { return s.deleteNodes(ids, true) }
func (s *Store) deleteNodes(ids []string, importing bool) error {
	if len(ids) == 0 || !importing && len(ids) > 500 {
		return errors.New("select 1-500 revoked nodes")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !fleet.SafeName(id) || seen[id] {
			return errors.New("invalid or duplicate node ID")
		}
		seen[id] = true
	}
	err := s.change(func(d *diskState) error {
		for _, id := range ids {
			n := d.Nodes[id]
			if n == nil {
				return errors.New("unknown node")
			}
			if importing {
				if n.PublicKey != "" || !strings.HasPrefix(id, "merit-") {
					return errors.New("cannot cancel registered node")
				}
			} else if !n.Revoked {
				return errors.New("revoke node access before deleting its record")
			}
		}
		for _, id := range ids {
			for rolloutID, rollout := range d.Rollouts {
				contains := false
				nodes := make([]string, 0, len(rollout.Nodes))
				tasks := make([]string, 0, len(rollout.Tasks))
				for i, nodeID := range rollout.Nodes {
					if nodeID == id {
						contains = true
						if i < len(rollout.Tasks) {
							delete(d.Tasks, rollout.Tasks[i])
						}
						continue
					}
					nodes = append(nodes, nodeID)
					if i < len(rollout.Tasks) {
						tasks = append(tasks, rollout.Tasks[i])
					}
				}
				if !contains {
					continue
				}
				if rollout.Status == "canary" || rollout.Status == "running" {
					rollout.Status = "failed"
				}
				if len(nodes) == 0 || len(tasks) == 0 {
					delete(d.Rollouts, rolloutID)
					continue
				}
				rollout.Nodes = nodes
				rollout.Tasks = tasks
			}
			for taskID, task := range d.Tasks {
				if task.NodeID == id {
					delete(d.Tasks, taskID)
				}
			}
			for hash, token := range d.Tokens {
				if token.NodeID == id {
					delete(d.Tokens, hash)
				}
			}
			delete(d.Nodes, id)
		}
		return nil
	})
	if err == nil {
		s.notify()
	}
	return err
}

func (s *Store) Node(id string) *Node {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneNode(s.disk.Nodes[id])
}

// nodeIdentity returns only the data needed for transport authentication and
// acknowledgments. Traffic snapshots and published models can be large.
func (s *Store) nodeIdentity(id string) *Node {
	s.mu.RLock()
	defer s.mu.RUnlock()
	node := s.disk.Nodes[id]
	if node == nil {
		return nil
	}
	identity := &Node{ID: node.ID, PublicKey: node.PublicKey, Revoked: node.Revoked}
	if node.Desired != nil {
		identity.Desired = &fleet.DesiredState{Revision: node.Desired.Revision, Digest: node.Desired.Digest}
	}
	return identity
}
func (s *Store) Nodes() []*Node {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Node, 0, len(s.disk.Nodes))
	for _, n := range s.disk.Nodes {
		out = append(out, cloneNode(n))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// NodeSummaries returns all nodes without copying bulky runtime logs/connections
// or full desired YAML models.
func (s *Store) NodeSummaries() []*Node {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Node, 0, len(s.disk.Nodes))
	for _, n := range s.disk.Nodes {
		out = append(out, cloneNodeSummary(n))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// SubscriptionNode is the subset of a published node used to render subscriptions.
// Model and Sidecars are supplied only when the caller has not cached the digest.
type SubscriptionNode struct {
	ID, Name, Address, Digest string
	Model                     json.RawMessage
	Sidecars                  []fleet.Sidecar
	Traffic                   map[string]fleet.Usage
	Applied                   bool
	Online                    bool
	Running                   bool
}

func (s *Store) SubscriptionNodes(cachedDigests map[string]string) []SubscriptionNode {
	s.mu.RLock()
	now := time.Now()
	out := make([]SubscriptionNode, 0, len(s.disk.Nodes))
	for _, node := range s.disk.Nodes {
		desired := node.Desired
		if node.Revoked || desired == nil {
			continue
		}
		view := SubscriptionNode{
			ID: node.ID, Name: node.Name, Address: node.EffectiveAddress(), Digest: desired.Digest,
			Traffic: maps.Clone(node.Status.Traffic),
			Applied: node.Status.Revision == desired.Revision && node.Status.Digest == desired.Digest,
			Online:  node.Online(now),
			Running: node.Status.Running,
		}
		if desired.Digest == "" || cachedDigests[node.ID] != desired.Digest {
			view.Model = slices.Clone(desired.Model)
			view.Sidecars = slices.Clone(desired.Sidecars)
		}
		out = append(out, view)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Store) Task(id string) *fleet.Task {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t := s.disk.Tasks[id]
	if t == nil {
		return nil
	}
	return cloneTaskSummary(t, false)
}

func (s *Store) Tasks() []*fleet.Task {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*fleet.Task, 0, len(s.disk.Tasks))
	for _, t := range s.disk.Tasks {
		out = append(out, cloneTaskSummary(t, false))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (s *Store) RecentTasks(limit int, omitLargePayloads bool) []*fleet.Task {
	s.mu.RLock()
	defer s.mu.RUnlock()
	all := make([]*fleet.Task, 0, len(s.disk.Tasks))
	for _, t := range s.disk.Tasks {
		all = append(all, t)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].CreatedAt.Before(all[j].CreatedAt) })
	if limit > 0 && len(all) > limit {
		all = all[len(all)-limit:]
	}
	out := make([]*fleet.Task, 0, len(all))
	for _, t := range all {
		out = append(out, cloneTaskSummary(t, omitLargePayloads))
	}
	return out
}

func queue(d *diskState, id, kind, key string, payload json.RawMessage, ttl time.Duration) (*fleet.Task, error) {
	return queueWithID(d, "", id, kind, key, payload, ttl, false)
}

func queueWithID(d *diskState, taskID, id, kind, key string, payload json.RawMessage, ttl time.Duration, encrypted bool) (*fleet.Task, error) {
	n := d.Nodes[id]
	if n == nil || n.Revoked {
		return nil, errors.New("unknown or revoked node")
	}
	if key == "" || len(key) > 200 {
		return nil, errors.New("idempotency key required (max 200 bytes)")
	}
	for _, t := range d.Tasks {
		if t.NodeID == id && t.IdempotencyKey == key {
			if t.Kind != kind || t.Encrypted != encrypted || string(t.Payload) != string(payload) {
				return nil, errors.New("idempotency key conflicts with existing task")
			}
			return t, nil
		}
	}
	if encrypted && (!fleet.RequiresEncryptedTaskPayload(kind) || n.EncryptionPublicKey == "" || !fleet.Supports(n.Status.Capabilities, kind)) {
		return nil, errors.New("node is not ready for encrypted credential delivery")
	}
	if fleet.RequiresEncryptedTaskPayload(kind) && !encrypted {
		return nil, errors.New("task payload must be encrypted")
	}
	if taskID == "" {
		taskID = fleet.ID()
	} else {
		if !fleet.SafeName(taskID) {
			return nil, errors.New("invalid task ID")
		}
		if d.Tasks[taskID] != nil {
			return nil, errors.New("task ID already exists")
		}
	}
	if ttl <= 0 || ttl > 24*time.Hour {
		return nil, errors.New("task lifetime must be between zero and 24 hours")
	}
	if len(d.Tasks) >= 10000 {
		retained := map[string]bool{}
		for _, rollout := range d.Rollouts {
			if rollout.Status == "canary" || rollout.Status == "running" {
				for _, task := range rollout.Tasks {
					retained[task] = true
				}
			}
		}
		for k, t := range d.Tasks {
			if !retained[k] && t.Status != "pending" && t.Status != "leased" && time.Since(t.ExpiresAt) > 24*time.Hour {
				delete(d.Tasks, k)
			}
		}
		if len(d.Tasks) >= 10000 {
			return nil, errors.New("task queue full")
		}
	}
	createdAt := time.Now().UTC()
	for _, queued := range d.Tasks {
		if !queued.CreatedAt.Before(createdAt) {
			createdAt = queued.CreatedAt.Add(time.Nanosecond)
		}
	}
	t := &fleet.Task{ID: taskID, NodeID: id, Kind: kind, IdempotencyKey: key, Payload: payload, Encrypted: encrypted, CreatedAt: createdAt, ExpiresAt: createdAt.Add(ttl), Status: "pending"}
	d.Tasks[t.ID] = t
	return t, nil
}

func (s *Store) Enqueue(id, kind, key string, payload json.RawMessage, ttl time.Duration) (*fleet.Task, error) {
	if !fleet.Supports(fleet.TaskKinds, kind) {
		return nil, errors.New("unknown task kind")
	}
	if fleet.RequiresEncryptedTaskPayload(kind) {
		return nil, errors.New("task payload must be encrypted")
	}
	var out *fleet.Task
	err := s.change(func(d *diskState) error {
		t, err := queue(d, id, kind, key, payload, ttl)
		out = cloneTask(t)
		return err
	})
	if err == nil {
		s.notify()
	}
	return out, err
}

func (s *Store) EnqueueEncrypted(id, taskID, kind string, payload json.RawMessage, ttl time.Duration) (*fleet.Task, error) {
	if !fleet.Supports(fleet.TaskKinds, kind) || !fleet.RequiresEncryptedTaskPayload(kind) {
		return nil, errors.New("task kind does not accept encrypted credentials")
	}
	if err := fleet.ValidateEncryptedTaskPayload(payload); err != nil {
		return nil, err
	}
	var out *fleet.Task
	err := s.change(func(d *diskState) error {
		task, err := queueWithID(d, taskID, id, kind, taskID, payload, ttl, true)
		if err == nil {
			out = cloneTask(task)
		}
		return err
	})
	if err == nil {
		s.notify()
	}
	return out, err
}

var ErrDesiredRevisionChanged = errors.New("node policy revision has changed")

func (s *Store) RetryDesired(id string, revision uint64) (*fleet.DesiredState, error) {
	var out *fleet.DesiredState
	err := s.change(func(d *diskState) error {
		n := d.Nodes[id]
		if n == nil || n.Revoked || n.Desired == nil || n.Desired.Revision != revision {
			return ErrDesiredRevisionChanged
		}
		out = cloneDesiredState(n.Desired)
		return reconcileDesired(d, id, true)
	})
	if err == nil {
		s.notify()
	}
	return out, err
}

func (s *Store) SetDesired(id string, state fleet.DesiredState) (*fleet.DesiredState, error) {
	var out *fleet.DesiredState
	err := s.change(func(d *diskState) error {
		n := d.Nodes[id]
		if n == nil || n.Revoked {
			return errors.New("unknown or revoked node")
		}
		state.NodeID = id
		state.Metering = "agent"
		state.Revision = 1
		var err error
		state.Digest, err = state.ContentDigest()
		if err != nil {
			return err
		}
		if n.Desired != nil {
			if n.Desired.Digest == state.Digest {
				out = cloneDesiredState(n.Desired)
				return reconcileDesired(d, id, true)
			}
			state.Revision = n.Desired.Revision + 1
		}
		if err = state.Validate(); err != nil {
			return err
		}
		for _, t := range d.Tasks {
			if t.NodeID == id && t.Kind == "apply-state" && (t.Status == "pending" || t.Status == "leased") {
				t.Status = "superseded"
			}
		}
		payload, _ := json.Marshal(state)
		if _, err = queue(d, id, "apply-state", fmt.Sprintf("state:%d:%s", state.Revision, state.Digest), payload, 24*time.Hour); err != nil {
			return err
		}
		n.Desired = cloneDesiredState(&state)
		out = cloneDesiredState(&state)
		compactTasksLocked(d)
		return nil
	})
	if err == nil {
		s.notify()
	}
	return out, err
}

// reconcileDesired creates a fresh task after expiry or explicit retry. A task
// ID is never resurrected: nodes retain receipts for their original lifetime.
func reconcileDesired(d *diskState, id string, retry bool) error {
	n := d.Nodes[id]
	if n.Desired == nil || (n.Status.Revision == n.Desired.Revision && n.Status.Digest == n.Desired.Digest) {
		return nil
	}
	var latest *fleet.Task
	for _, task := range d.Tasks {
		if task.NodeID != id || task.Kind != "apply-state" {
			continue
		}
		var desired fleet.DesiredState
		if json.Unmarshal(task.Payload, &desired) != nil || desired.Digest != n.Desired.Digest || desired.Revision != n.Desired.Revision {
			continue
		}
		if (task.Status == "pending" || task.Status == "leased") && time.Now().Before(task.ExpiresAt) {
			return nil
		}
		if latest == nil || task.CreatedAt.After(latest.CreatedAt) {
			latest = task
		}
	}
	if latest != nil && !retry && (latest.Status == "failed" || latest.Status == "success" || latest.Status == "unsupported") {
		return nil
	}
	payload, err := json.Marshal(n.Desired)
	if err != nil {
		return err
	}
	_, err = queue(d, id, "apply-state", fmt.Sprintf("state:%d:%s:%s", n.Desired.Revision, n.Desired.Digest, fleet.ID()), payload, 24*time.Hour)
	return err
}
func checkIdentity(n *Node, key []string) error {
	if n == nil || n.Revoked || (len(key) > 0 && n.PublicKey != key[0]) {
		return errors.New("unknown, revoked, or rebound node")
	}
	return nil
}

func cancelEncryptedTasksForNode(d *diskState, nodeID string) {
	for _, task := range d.Tasks {
		if task.NodeID != nodeID || !task.Encrypted || (task.Status != "pending" && task.Status != "leased") {
			continue
		}
		task.Status = "cancelled"
		task.LeaseUntil = time.Time{}
	}
}

func (s *Store) UpdateStatus(id string, status fleet.Status, key ...string) error {
	keyChanged := false
	reconciledTask := false
	s.mu.Lock()
	n := s.disk.Nodes[id]
	if err := checkIdentity(n, key); err != nil {
		s.mu.Unlock()
		return err
	}
	if len(status.Capabilities) > 50 || len(status.Traffic) > 50000 {
		s.mu.Unlock()
		return errors.New("oversized status")
	}
	if status.EncryptionPublicKey != "" {
		if err := fleet.ValidateEncryptionPublicKey(status.EncryptionPublicKey); err != nil {
			s.mu.Unlock()
			return err
		}
	}
	cleanIP := fleet.PublicIP(status.PublicIP)
	nextSeenIP := n.SeenIP
	if cleanIP != "" {
		nextSeenIP = cleanIP
	}
	effectiveEncKey := n.EncryptionPublicKey
	if status.EncryptionPublicKey != "" {
		effectiveEncKey = status.EncryptionPublicKey
	}
	structural := n.LastSeen.IsZero() ||
		nextSeenIP != n.SeenIP ||
		n.NeedsUpgrade ||
		effectiveEncKey != n.EncryptionPublicKey ||
		status.Version != n.Status.Version ||
		status.Protocol != n.Status.Protocol ||
		status.OS != n.Status.OS ||
		status.Arch != n.Status.Arch ||
		status.Revision != n.Status.Revision ||
		status.Digest != n.Status.Digest ||
		!slices.Equal(status.Capabilities, n.Status.Capabilities)
	needsReconcile := n.Desired != nil && (status.Revision != n.Desired.Revision || status.Digest != n.Desired.Digest)
	if structural || needsReconcile {
		beforeTasks := len(s.disk.Tasks)
		err := s.changeLocked(func(d *diskState) error {
			dn := d.Nodes[id]
			if err := checkIdentity(dn, key); err != nil {
				return err
			}
			st := cloneStatus(status)
			if st.EncryptionPublicKey != "" {
				if dn.EncryptionPublicKey != st.EncryptionPublicKey {
					keyChanged = true
					cancelEncryptedTasksForNode(d, id)
				}
				dn.EncryptionPublicKey = st.EncryptionPublicKey
			} else {
				st.EncryptionPublicKey = dn.EncryptionPublicKey
			}
			dn.Status = st
			dn.Status.PublicIP = cleanIP
			if cleanIP != "" {
				dn.SeenIP = cleanIP
			}
			dn.NeedsUpgrade = false
			dn.LastSeen = time.Now().UTC()
			if err := reconcileDesired(d, id, false); err != nil {
				return err
			}
			compactTasksLocked(d)
			return nil
		})
		reconciledTask = err == nil && len(s.disk.Tasks) != beforeTasks
		s.mu.Unlock()
		if err == nil && (keyChanged || reconciledTask) {
			s.notify()
		}
		return err
	}
	// Steady-state telemetry update: update RAM immediately and coalesce disk flush.
	st := cloneStatus(status)
	st.EncryptionPublicKey = n.EncryptionPublicKey
	st.PublicIP = cleanIP
	n.Status = st
	n.LastSeen = time.Now().UTC()
	s.dirty = true
	var flushErr error
	if s.flushEvery <= 0 || time.Since(s.lastFlush) >= s.flushEvery {
		flushErr = s.persistLocked(s.disk)
	}
	s.mu.Unlock()
	return flushErr
}

// Heartbeat updates presence only, so a slow task cannot erase fresh runtime data.
func (s *Store) Heartbeat(id, publicIP, key string, latencyMS ...int64) error {
	s.mu.Lock()
	n := s.disk.Nodes[id]
	if err := checkIdentity(n, []string{key}); err != nil {
		s.mu.Unlock()
		return err
	}
	ip := fleet.PublicIP(publicIP)
	ipChanged := ip != "" && ip != n.SeenIP
	firstSeen := n.LastSeen.IsZero()
	if ipChanged || firstSeen {
		err := s.changeLocked(func(d *diskState) error {
			dn := d.Nodes[id]
			if err := checkIdentity(dn, []string{key}); err != nil {
				return err
			}
			if ip != "" {
				dn.SeenIP = ip
			}
			dn.LastSeen = time.Now().UTC()
			if len(latencyMS) > 0 {
				dn.LatencyMS = min(10_000, max(0, latencyMS[0]))
			}
			return nil
		})
		s.mu.Unlock()
		return err
	}
	n.LastSeen = time.Now().UTC()
	if len(latencyMS) > 0 {
		n.LatencyMS = min(10_000, max(0, latencyMS[0]))
	}
	s.dirty = true
	var flushErr error
	if s.flushEvery <= 0 || time.Since(s.lastFlush) >= s.flushEvery {
		flushErr = s.persistLocked(s.disk)
	}
	s.mu.Unlock()
	return flushErr
}

// Claim persists a lease before handing out a task, including after restarts.
func (s *Store) Claim(id string, now time.Time, key ...string) ([]fleet.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := checkIdentity(s.disk.Nodes[id], key); err != nil {
		return nil, err
	}
	out := []fleet.Task{}
	work := false
	for _, task := range s.disk.Tasks {
		if task.NodeID == id && (task.Status == "pending" || task.Status == "leased" &&
			(!now.Before(task.ExpiresAt) || !now.Before(task.LeaseUntil))) {
			work = true
			break
		}
	}
	if !work {
		for _, rollout := range s.disk.Rollouts {
			if rollout.Status == "canary" || rollout.Status == "running" {
				work = true
				break
			}
		}
	}
	if !work {
		return out, nil
	}
	err := s.changeLocked(func(d *diskState) error {
		n := d.Nodes[id]
		ordered := make([]*fleet.Task, 0)
		for _, t := range d.Tasks {
			if t.NodeID == id {
				ordered = append(ordered, t)
			}
		}
		sort.Slice(ordered, func(i, j int) bool { return ordered[i].CreatedAt.Before(ordered[j].CreatedAt) })
		for _, t := range ordered {
			if t.Status != "pending" && t.Status != "leased" {
				continue
			}
			if !now.Before(t.ExpiresAt) {
				t.Status = "expired"
				continue
			}
			if t.Status == "leased" && now.Before(t.LeaseUntil) {
				continue
			}
			if t.Attempts >= 3 {
				t.Status = "failed"
				t.Result = &fleet.Result{TaskID: t.ID, Status: "failed", Error: "receipt timeout after three deliveries"}
				continue
			}
			if !fleet.Supports(fleet.TaskKinds, t.Kind) || !fleet.Supports(n.Status.Capabilities, t.Kind) {
				n.NeedsUpgrade = true
				continue
			}
			t.Attempts++
			t.Status = "leased"
			lease := 2 * time.Minute
			if t.Kind == "cert-issue" || t.Kind == "cert-renew" {
				lease = 15 * time.Minute
			}
			t.LeaseUntil = now.Add(lease)
			out = append(out, *cloneTask(t))
			break
		}
		advanceRollouts(d)
		return nil
	})
	return out, err
}
func (s *Store) Result(id string, r fleet.Result, key ...string) error {
	err := s.change(func(d *diskState) error {
		if err := checkIdentity(d.Nodes[id], key); err != nil {
			return err
		}
		t := d.Tasks[r.TaskID]
		if t == nil || t.NodeID != id {
			return errors.New("unknown task")
		}
		if r.Status != "success" && r.Status != "failed" && r.Status != "unsupported" {
			return errors.New("invalid task result")
		}
		if t.Result != nil {
			return nil
		}
		if t.Status == "superseded" || t.Status == "cancelled" || t.Status == "expired" {
			return nil
		}
		if t.Status != "leased" {
			return errors.New("task not delivered")
		}
		t.Status = r.Status
		t.Result = cloneResult(&r)
		if r.Status == "unsupported" {
			d.Nodes[id].NeedsUpgrade = true
		}
		advanceRollouts(d)
		compactTasksLocked(d)
		return nil
	})
	if err == nil {
		s.notify()
	}
	return err
}

func (s *Store) ImportNode(id, name, address string) (*Node, bool, error) {
	if !fleet.SafeName(id) {
		return nil, false, errors.New("invalid imported node ID")
	}
	var out *Node
	created := false
	err := s.change(func(d *diskState) error {
		if n := d.Nodes[id]; n != nil {
			out = cloneNode(n)
			return nil
		}
		n := &Node{ID: id, Name: name, Address: address, CreatedAt: time.Now().UTC()}
		d.Nodes[id] = n
		out = cloneNode(n)
		created = true
		return nil
	})
	return out, created, err
}

func (s *Store) WaitChannel() <-chan struct{} { s.mu.RLock(); defer s.mu.RUnlock(); return s.wake }
