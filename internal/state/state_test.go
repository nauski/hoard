package state

import (
	"encoding/json"
	"path/filepath"
	"strings"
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
	s.SetVerify(VerifyResult{Time: time.Now(), OK: true, Client: "host", File: "/a.txt", Bytes: 11}, nil)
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

// A client's anomaly carries no storage, and the field is left out of the
// state file then; one written before the field existed loads with it empty.
func TestAnomalyStorageIsOptional(t *testing.T) {
	raw, err := json.Marshal(Anomaly{PrevID: "p"})
	if err != nil || strings.Contains(string(raw), "storage") {
		t.Fatalf("client anomaly = %s, %v; want no storage key", raw, err)
	}
	var a Anomaly
	if err := json.Unmarshal([]byte(`{"prev_id":"p","held":true}`), &a); err != nil || a.Storage != "" || !a.Held {
		t.Fatalf("old anomaly = %+v, %v", a, err)
	}
	raw, _ = json.Marshal(Anomaly{Storage: "b"})
	if !strings.Contains(string(raw), `"storage":"b"`) {
		t.Fatalf("folder-set anomaly = %s, want its storage", raw)
	}
}
