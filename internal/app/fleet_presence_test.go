package app

import (
	"testing"
	"time"

	"github.com/hlonglin/unifiedproxy/internal/fleet"
)

func TestFleetAutomaticAddressFeedsSubscriptions(t *testing.T) {
	a := fleetTestApp(t)
	n, err := a.fleet.store.AddNode("auto", "")
	if err != nil {
		t.Fatal(err)
	}
	f := a.fleet
	f.mu.Lock()
	ed, err := f.editor(n.ID)
	f.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	in := Inbound{ID: "auto-in", Name: "socks", Type: "socks", Listen: "0.0.0.0", Port: 12345, Enabled: true, Clients: []Client{{ID: "alice", Name: "alice", Username: "alice", Password: "password", Enabled: true}}}
	if err = ed.manager.saveInbound(in); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	desired, err := f.publish(n.ID, ed, nil)
	f.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err = a.refreshFleetSubscriptions(); err != nil {
		t.Fatal(err)
	}
	a.manager.mu.Lock()
	token := a.manager.state.SubscriptionTokens["alice"]
	path := subscriptionPublicPath(a.manager.state.Settings, token)
	a.manager.mu.Unlock()
	restarted := &CoreManager{dataDir: a.manager.dataDir, fleetControl: true}
	if err := restarted.load(); err != nil {
		t.Fatal(err)
	}
	if restarted.state.SubscriptionTokens["alice"] != token {
		t.Fatal("control must preserve child subscriptions across restart")
	}
	assertAddress := func(want string) {
		t.Helper()
		snapshot, _, _ := a.fleetSubscriptionSnapshot(path)
		if want == "" {
			if len(snapshot.Clients) != 0 {
				t.Fatal("unresolved address exported")
			}
			return
		}
		if len(snapshot.Clients) != 1 || snapshot.Clients[0].Server != want {
			t.Fatal("subscription address mismatch", snapshot.Clients)
		}
	}
	assertAddress("")
	if err = f.store.UpdateStatus(n.ID, fleet.Status{PublicIP: "1.1.1.1"}); err != nil {
		t.Fatal(err)
	}
	assertAddress("1.1.1.1")
	if err = f.store.UpdateNode(n.ID, n.Name, "proxy.example"); err != nil {
		t.Fatal(err)
	}
	assertAddress("proxy.example")
	if err = f.store.UpdateNode(n.ID, n.Name, ""); err != nil {
		t.Fatal(err)
	}
	assertAddress("1.1.1.1")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	status := fleet.Status{PublicIP: "1.1.1.1", Revision: desired.Revision, Digest: desired.Digest,
		Traffic: map[string]fleet.Usage{"auto-in:alice": {Up: 12, Down: 34, ExpiryTime: expiry}}}
	if err = f.store.UpdateStatus(n.ID, status); err != nil {
		t.Fatal(err)
	}
	snapshot, _, ok := a.fleetSubscriptionSnapshot(path)
	if !ok || len(snapshot.Clients) != 1 {
		t.Fatal("subscription missing after reporting traffic")
	}
	client := snapshot.Clients[0].Client
	if client.Traffic.Up != 12 || client.Traffic.Down != 34 || client.ExpiryTime != expiry {
		t.Fatal("cached model hid live traffic or applied expiry")
	}
	in.Port = 12346
	if err = ed.manager.saveInbound(in); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	_, err = f.publish(n.ID, ed, nil)
	f.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _, ok = a.fleetSubscriptionSnapshot(path)
	if !ok || len(snapshot.Clients) != 1 || snapshot.Clients[0].Inbound.Port != 12346 || snapshot.Clients[0].Client.ExpiryTime == expiry {
		t.Fatal("subscription did not refresh its published model or kept the expiry from the old revision")
	}
}
