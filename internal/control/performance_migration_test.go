package control

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

func TestLegacyFleetJSONSeamlessMigrationAndCompaction(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := enrollTest(t, s)

	desired := fleet.DesiredState{
		NodeID:     n.ID,
		Revision:   3,
		Metering:   "agent",
		MihomoYAML: "mode: rule\n" + strings.Repeat("# rule-padding\n", 400),
		Model:      json.RawMessage(`{"inbounds":[{"id":"in-1","port":443}]}`),
	}
	desired.Digest, err = desired.ContentDigest()
	if err != nil {
		t.Fatal(err)
	}
	heavyLogs := strings.Repeat("INFO connection accepted from 198.51.100.1\n", 1200)
	details, _ := json.Marshal(map[string]any{
		"logs":                            []string{heavyLogs},
		"connections":                     map[string]any{"connections": []any{map[string]string{"id": "c1"}}},
		"cloudflareCredentialsConfigured": true,
		"cloudflareCredentials":           []map[string]string{{"id": "cf-1", "name": "main"}},
		"managedCertificates":             []map[string]string{{"name": "example.com"}},
	})
	traffic := map[string]fleet.Usage{"in-1": {Up: 12345, Down: 67890, AllTimeUp: 12345, AllTimeDown: 67890}}

	legacyDisk := diskState{
		Format:   1,
		Rollouts: map[string]*Rollout{},
		Tokens:   map[string]Token{},
		Nodes: map[string]*Node{
			n.ID: {
				ID:        n.ID,
				Name:      "prod-hk",
				Address:   "hk.example.com",
				SeenIP:    "203.0.113.10",
				PublicKey: n.PublicKey,
				CreatedAt: time.Now().UTC().Add(-24 * time.Hour),
				LastSeen:  time.Now().UTC(),
				Desired:   &desired,
				Status: fleet.Status{
					Version:      "v1.8.0",
					Protocol:     1,
					Capabilities: []string{"apply-state", "collect-status"},
					Running:      true,
					Revision:     3,
					Digest:       desired.Digest,
					Traffic:      traffic,
					Details:      details,
				},
			},
		},
		Tasks: map[string]*fleet.Task{},
	}
	payloadBytes, _ := json.Marshal(desired)
	for i := 0; i < 40; i++ {
		tid := fmt.Sprintf("legacy-task-%03d", i)
		created := time.Now().UTC().Add(-time.Duration(40-i) * time.Minute)
		legacyDisk.Tasks[tid] = &fleet.Task{
			ID:             tid,
			NodeID:         n.ID,
			Kind:           "apply-state",
			IdempotencyKey: fmt.Sprintf("state:%d:%s", i+1, desired.Digest),
			Payload:        payloadBytes,
			CreatedAt:      created,
			ExpiresAt:      created.Add(time.Hour),
			Status:         "success",
			Result:         &fleet.Result{TaskID: tid, Status: "success"},
		}
	}
	legacyBytes, err := json.MarshalIndent(legacyDisk, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	fleetPath := filepath.Join(dir, "fleet.json")
	if err := fleet.WriteFile(fleetPath, legacyBytes, 0600); err != nil {
		t.Fatal(err)
	}

	migrated, err := Open(dir)
	if err != nil {
		t.Fatalf("failed to open legacy v1.8.0 fleet.json: %v", err)
	}
	if err := migrated.Flush(); err != nil {
		t.Fatalf("failed to flush migrated store: %v", err)
	}
	compactedInfo, err := os.Stat(fleetPath)
	if err != nil {
		t.Fatal(err)
	}
	if compactedInfo.Size() >= int64(len(legacyBytes))/3 {
		t.Fatalf("expected fleet.json to compact significantly: before=%d after=%d", len(legacyBytes), compactedInfo.Size())
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("failed to reopen compacted store: %v", err)
	}
	got := reopened.Node(n.ID)
	if got == nil || got.Name != "prod-hk" || got.Address != "hk.example.com" || got.Desired == nil || got.Desired.Revision != 3 {
		t.Fatalf("node data lost after migration: %+v", got)
	}
	if got.Status.Traffic["in-1"].Down != 67890 {
		t.Fatalf("traffic counters lost after migration: %+v", got.Status.Traffic)
	}
	var keptDetails map[string]any
	if err := json.Unmarshal(got.Status.Details, &keptDetails); err != nil {
		t.Fatalf("managed metadata details invalid: %v", err)
	}
	if keptDetails["cloudflareCredentialsConfigured"] != true || keptDetails["managedCertificates"] == nil {
		t.Fatalf("expected certificate metadata to be preserved, got %+v", keptDetails)
	}
	if _, hasLogs := keptDetails["logs"]; hasLogs {
		t.Fatal("expected ephemeral logs to be stripped from disk persistence")
	}
}

func TestLongPollWakesImmediatelyOnNewTask(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := fleet.NewIdentity()
	token, err := s.IssueToken("lp-node", "")
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.Enroll(fleet.Enrollment{Token: token, PublicKey: id.Public()})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateStatus(n.ID, fleet.Status{Protocol: 1, Capabilities: []string{"collect-status"}}, n.PublicKey); err != nil {
		t.Fatal(err)
	}
	srv := &Server{Store: s}

	// Reject out-of-range wait values.
	badEnv, _ := fleet.Sign(id, n.ID, "POST /fleet/v1/poll", fleet.Poll{Wait: 99, Status: fleet.Status{Protocol: 1}})
	badBody, _ := json.Marshal(badEnv)
	badReq := httptest.NewRequest("POST", "/fleet/v1/poll", bytes.NewReader(badBody))
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != 400 {
		t.Fatalf("expected 400 for excessive wait, got %d", badRec.Code)
	}

	// Start a 5s long-poll and enqueue a task 80ms later; it must return promptly.
	pollEnv, _ := fleet.Sign(id, n.ID, "POST /fleet/v1/poll", fleet.Poll{
		Wait:   5,
		Status: fleet.Status{Protocol: 1, Capabilities: []string{"collect-status"}},
	})
	pollBody, _ := json.Marshal(pollEnv)
	req := httptest.NewRequest("POST", "/fleet/v1/poll", bytes.NewReader(pollBody))
	rec := httptest.NewRecorder()

	done := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		srv.ServeHTTP(rec, req)
		done <- time.Since(start)
	}()

	time.Sleep(80 * time.Millisecond)
	if _, err := s.Enqueue(n.ID, "collect-status", "lp-1", json.RawMessage(`{}`), time.Minute); err != nil {
		t.Fatal(err)
	}

	elapsed := <-done
	if rec.Code != 200 {
		t.Fatalf("long-poll failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if elapsed > 2*time.Second {
		t.Fatalf("long-poll did not wake promptly: elapsed=%v", elapsed)
	}
	var env fleet.Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	var resp fleet.PollResponse
	if err := json.Unmarshal(env.Payload, &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Tasks) != 1 || resp.Tasks[0].Kind != "collect-status" {
		t.Fatalf("expected 1 delivered task, got %+v", resp.Tasks)
	}
}
