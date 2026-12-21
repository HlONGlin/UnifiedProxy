package app

import (
	"testing"
)

func TestFleetMeritDuplicatePortAndIdentityRejected(t *testing.T) {
	for _, ports := range [][]meritPort{
		{{Port: 12345, Password: "one"}, {Port: 12345, Password: "two"}},
		{{ID: "same", Port: 12345, Password: "one"}, {ID: "same", Port: 23456, Password: "two"}},
		{{ID: "one", Port: 12345, Protocol: "tcp", Password: "one"}, {ID: "two", Port: 12345, Protocol: "TCP", Password: "two"}},
	} {
		if _, _, _, err := convertMerit(meritNode{ID: "legacy", Ports: ports}); err == nil {
			t.Fatal("ambiguous legacy ports accepted")
		}
	}
}

func TestFleetNaiveCertificateMustCoverActualDomain(t *testing.T) {
	a := fleetTestApp(t)
	c := testFleetCertificate(t)
	if err := a.fleet.saveCertificates(map[string]fleetCertificate{c.Name: c}); err != nil {
		t.Fatal(err)
	}
	n, err := a.fleet.store.AddNode("naive", "wrong.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.fleet.createSidecar(n.ID, fleetSidecarInput{Kind: "naive", Port: 443, Domain: "wrong.example", CertificateName: c.Name}); err == nil {
		t.Fatal("wrong domain certificate accepted")
	}
	if a.fleet.store.Node(n.ID).Desired != nil {
		t.Fatal("invalid recipe was published")
	}
}
