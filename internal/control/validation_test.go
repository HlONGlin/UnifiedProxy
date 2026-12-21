package control

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

func TestFleetCorruptStoreFailClosed(t *testing.T) {
	for _, kind := range []string{"null-node", "null-task", "empty-rollout", "bad-desired"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			s, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			n := enrollTest(t, s)
			d := cloneDiskState(s.disk)
			d.Rollouts = map[string]*Rollout{}
			switch kind {
			case "null-node":
				d.Nodes["bad"] = nil
			case "null-task":
				d.Tasks["bad"] = nil
			case "empty-rollout":
				d.Rollouts["bad"] = &Rollout{ID: "bad", Status: "canary", Nodes: []string{n.ID}}
			case "bad-desired":
				d.Nodes[n.ID].Desired = &fleet.DesiredState{NodeID: n.ID, Revision: 1}
			}
			if err := fleet.WriteJSON(filepath.Join(dir, "fleet.json"), d); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(dir); err == nil {
				t.Fatal("corrupt store opened")
			}
			if _, err := os.Stat(filepath.Join(dir, "fleet.json")); err != nil {
				t.Fatal(err)
			}
		})
	}
}
