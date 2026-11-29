package state

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSetVerifyRoundTrips(t *testing.T) {
	s, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if v := s.Snapshot().LastVerify; v != nil {
		t.Fatalf("expected nil LastVerify initially, got %+v", v)
	}
	s.SetVerify(VerifyResult{Time: time.Now(), OK: true, Client: "host", File: "/a.txt", Bytes: 11})
	v := s.Snapshot().LastVerify
	if v == nil || !v.OK || v.Client != "host" {
		t.Fatalf("unexpected LastVerify: %+v", v)
	}
}

func TestUpdateClientsEditsInPlaceAndPersists(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	s.SetClients(map[string]Client{"desk": {Hostname: "desk"}, "old": {Hostname: "old", Storage: "box"}})
	s.UpdateClients(func(m map[string]Client) {
		delete(m, "old")
		m["nas"] = Client{Hostname: "nas", Storage: "box"}
	})
	again, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	got := again.Snapshot().Clients
	if len(got) != 2 || got["nas"].Storage != "box" || got["desk"].Hostname != "desk" {
		t.Fatalf("clients after reload = %+v", got)
	}
}
