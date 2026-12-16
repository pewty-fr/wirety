package dns

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wirety/internal/domain/network"
)

// mockRecordRepository keeps DNS records in memory, keyed by ID.
type mockRecordRepository struct {
	records map[string]*network.DNSRecord
}

func newMockRecordRepository() *mockRecordRepository {
	return &mockRecordRepository{records: map[string]*network.DNSRecord{}}
}

func (m *mockRecordRepository) CreateDNSRecord(_ context.Context, r *network.DNSRecord) error {
	cp := *r
	m.records[r.ID] = &cp
	return nil
}

func (m *mockRecordRepository) GetDNSRecord(_ context.Context, networkID, recordID string) (*network.DNSRecord, error) {
	r, ok := m.records[recordID]
	if !ok || r.NetworkID != networkID {
		return nil, errors.New("DNS record not found")
	}
	cp := *r
	return &cp, nil
}

func (m *mockRecordRepository) UpdateDNSRecord(_ context.Context, r *network.DNSRecord) error {
	if _, ok := m.records[r.ID]; !ok {
		return errors.New("DNS record not found")
	}
	cp := *r
	m.records[r.ID] = &cp
	return nil
}

func (m *mockRecordRepository) DeleteDNSRecord(_ context.Context, networkID, recordID string) error {
	r, ok := m.records[recordID]
	if !ok || r.NetworkID != networkID {
		return errors.New("DNS record not found")
	}
	delete(m.records, recordID)
	return nil
}

func (m *mockRecordRepository) ListDNSRecords(_ context.Context, networkID string) ([]*network.DNSRecord, error) {
	var out []*network.DNSRecord
	for _, r := range m.records {
		if r.NetworkID == networkID {
			cp := *r
			out = append(out, &cp)
		}
	}
	return out, nil
}

// recordsFixture is network "corp" (zone corp.internal) with peer "laptop" and
// a route DNS mapping "nas".
type recordsFixture struct {
	service  *Service
	records  *mockRecordRepository
	notifier *mockWebSocketNotifier
}

func newRecordsFixture(t *testing.T) recordsFixture {
	t.Helper()
	peerRepo := newMockPeerRepository()
	peerRepo.networks["net1"] = &network.Network{ID: "net1", Name: "corp"}
	peerRepo.peers["net1"] = []*network.Peer{{ID: "p1", Name: "laptop", Address: "10.8.0.2"}}
	routeRepo := newMockRouteRepository()
	routeRepo.routes["r1"] = &network.Route{ID: "r1", NetworkID: "net1", Name: "lan", DestinationCIDR: "192.168.1.0/24"}
	dnsRepo := newMockDNSRepository()
	dnsRepo.mappings["m1"] = &network.DNSMapping{ID: "m1", RouteID: "r1", Name: "nas", IPAddress: "192.168.1.10"}

	f := recordsFixture{
		service:  NewService(dnsRepo, routeRepo, peerRepo),
		records:  newMockRecordRepository(),
		notifier: &mockWebSocketNotifier{},
	}
	f.service.SetRecordRepository(f.records)
	f.service.SetWebSocketNotifier(f.notifier)
	return f
}

func (f recordsFixture) create(t *testing.T, req network.DNSRecordRequest) *network.DNSRecord {
	t.Helper()
	r, err := f.service.CreateDNSRecord(context.Background(), "net1", &req)
	if err != nil {
		t.Fatalf("CreateDNSRecord(%+v) error = %v", req, err)
	}
	return r
}

func TestCreateDNSRecordInAPublicZone(t *testing.T) {
	f := newRecordsFixture(t)
	r := f.create(t, network.DNSRecordRequest{Zone: "Example.com.", Name: "git", Type: "a", Value: "192.168.1.20"})

	if r.FQDN != "git.example.com" || r.Zone != "example.com" || r.Type != "A" || r.TTL != network.DefaultDNSRecordTTL {
		t.Errorf("created record = %+v", r)
	}
	stored := f.records.records[r.ID]
	if stored == nil || stored.Value != "192.168.1.20" || stored.NetworkID != "net1" {
		t.Errorf("stored record = %+v", stored)
	}
	if len(f.notifier.notifiedNetworks) != 1 || f.notifier.notifiedNetworks[0] != "net1" {
		t.Errorf("notified networks = %v, want [net1]", f.notifier.notifiedNetworks)
	}
}

func TestCreateDNSRecordInTheNetworkZone(t *testing.T) {
	f := newRecordsFixture(t)
	// Spelt out, the network's zone is stored as the empty zone, so that the
	// record follows the network when it is renamed.
	r := f.create(t, network.DNSRecordRequest{Zone: "corp.internal", Name: "@", Type: "TXT", Value: "hello"})
	if r.Zone != "" || r.FQDN != "corp.internal" || r.Value != `"hello"` {
		t.Errorf("created record = %+v", r)
	}
}

func TestCreateDNSRecordWithTheZoneInItsValue(t *testing.T) {
	f := newRecordsFixture(t)
	// "@" in the value is the record's zone: here the network's.
	r := f.create(t, network.DNSRecordRequest{Name: "@", Type: "MX", Value: "10 @"})
	if r.Value != "10 corp.internal." {
		t.Errorf("value = %q, want %q", r.Value, "10 corp.internal.")
	}
	// A name of one label is not taken as relative to the zone.
	_, err := f.service.CreateDNSRecord(context.Background(), "net1",
		&network.DNSRecordRequest{Name: "www", Type: "CNAME", Value: "git"})
	if err == nil || !strings.Contains(err.Error(), "write git.corp.internal") {
		t.Errorf("CreateDNSRecord(CNAME git) error = %v, want it to suggest git.corp.internal", err)
	}
}

func TestCreateDNSRecordRejects(t *testing.T) {
	tests := []struct {
		name     string
		existing []network.DNSRecordRequest
		req      network.DNSRecordRequest
		wantErr  string
	}{
		{
			name:    "invalid value",
			req:     network.DNSRecordRequest{Name: "x", Type: "A", Value: "not-an-ip"},
			wantErr: "validation failed",
		},
		{
			name:     "same record twice",
			existing: []network.DNSRecordRequest{{Zone: "example.com", Name: "git", Type: "A", Value: "10.0.0.1"}},
			req:      network.DNSRecordRequest{Zone: "EXAMPLE.com", Name: "GIT", Type: "A", Value: "10.0.0.1"},
			wantErr:  "already exists",
		},
		{
			name:     "CNAME on a name with records",
			existing: []network.DNSRecordRequest{{Zone: "example.com", Name: "git", Type: "A", Value: "10.0.0.1"}},
			req:      network.DNSRecordRequest{Zone: "example.com", Name: "git", Type: "CNAME", Value: "lb.example.net"},
			wantErr:  "cannot have any other record",
		},
		{
			name:     "record on a name with a CNAME",
			existing: []network.DNSRecordRequest{{Zone: "example.com", Name: "git", Type: "CNAME", Value: "lb.example.net"}},
			req:      network.DNSRecordRequest{Zone: "example.com", Name: "git", Type: "TXT", Value: "x"},
			wantErr:  "has a CNAME record",
		},
		{
			name:    "CNAME on a peer name",
			req:     network.DNSRecordRequest{Name: "laptop", Type: "CNAME", Value: "other.example.net"},
			wantErr: "name of peer laptop",
		},
		{
			name:    "CNAME on a route DNS mapping",
			req:     network.DNSRecordRequest{Zone: "corp.internal", Name: "nas", Type: "CNAME", Value: "other.example.net"},
			wantErr: "address of a route",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRecordsFixture(t)
			for _, e := range tt.existing {
				f.create(t, e)
			}
			before := len(f.records.records)
			_, err := f.service.CreateDNSRecord(context.Background(), "net1", &tt.req)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("CreateDNSRecord() error = %v, want it to contain %q", err, tt.wantErr)
			}
			if len(f.records.records) != before {
				t.Errorf("a refused record was stored")
			}
		})
	}
}

func TestCreateDNSRecordAllowed(t *testing.T) {
	f := newRecordsFixture(t)
	// Several records of a name and type, records of several types on a name,
	// and a CNAME on a name nothing else has.
	f.create(t, network.DNSRecordRequest{Zone: "example.com", Name: "www", Type: "A", Value: "10.0.0.1"})
	f.create(t, network.DNSRecordRequest{Zone: "example.com", Name: "www", Type: "A", Value: "10.0.0.2"})
	f.create(t, network.DNSRecordRequest{Zone: "example.com", Name: "www", Type: "TXT", Value: "x"})
	f.create(t, network.DNSRecordRequest{Zone: "example.com", Name: "git", Type: "CNAME", Value: "www.example.com"})
	// An address over a peer's own: the jump peers serve the record instead.
	f.create(t, network.DNSRecordRequest{Name: "laptop", Type: "A", Value: "10.0.0.9"})
	if len(f.records.records) != 5 {
		t.Errorf("stored %d records, want 5", len(f.records.records))
	}
}

func TestUpdateDNSRecord(t *testing.T) {
	f := newRecordsFixture(t)
	cname := f.create(t, network.DNSRecordRequest{Zone: "example.com", Name: "git", Type: "CNAME", Value: "lb.example.net"})
	f.create(t, network.DNSRecordRequest{Zone: "example.com", Name: "www", Type: "A", Value: "10.0.0.1"})
	ctx := context.Background()

	// A CNAME does not conflict with itself.
	updated, err := f.service.UpdateDNSRecord(ctx, "net1", cname.ID, &network.DNSRecordRequest{Zone: "example.com", Name: "git", Type: "CNAME", Value: "lb2.example.net", TTL: 30})
	if err != nil {
		t.Fatalf("UpdateDNSRecord() error = %v", err)
	}
	if updated.Value != "lb2.example.net." || updated.TTL != 30 || updated.FQDN != "git.example.com" {
		t.Errorf("updated record = %+v", updated)
	}

	// A refused update leaves the stored record as it was.
	_, err = f.service.UpdateDNSRecord(ctx, "net1", cname.ID, &network.DNSRecordRequest{Zone: "example.com", Name: "www", Type: "CNAME", Value: "lb.example.net"})
	if err == nil || !strings.Contains(err.Error(), "cannot have any other record") {
		t.Fatalf("UpdateDNSRecord() onto www error = %v, want a CNAME conflict", err)
	}
	if got := f.records.records[cname.ID]; got.Name != "git" || got.Value != "lb2.example.net." {
		t.Errorf("stored record after a refused update = %+v", got)
	}

	if _, err := f.service.UpdateDNSRecord(ctx, "net1", "missing", &network.DNSRecordRequest{Name: "x", Type: "A", Value: "10.0.0.1"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("UpdateDNSRecord() of a missing record error = %v, want not found", err)
	}
	if len(f.notifier.notifiedNetworks) != 3 {
		t.Errorf("notified %d times, want 3 (two creations and one update)", len(f.notifier.notifiedNetworks))
	}
}

func TestDeleteDNSRecord(t *testing.T) {
	f := newRecordsFixture(t)
	r := f.create(t, network.DNSRecordRequest{Zone: "example.com", Name: "git", Type: "A", Value: "10.0.0.1"})
	ctx := context.Background()

	if err := f.service.DeleteDNSRecord(ctx, "other-net", r.ID); err == nil {
		t.Error("DeleteDNSRecord() from another network succeeded")
	}
	if err := f.service.DeleteDNSRecord(ctx, "net1", r.ID); err != nil {
		t.Fatalf("DeleteDNSRecord() error = %v", err)
	}
	if len(f.records.records) != 0 {
		t.Error("the record is still stored")
	}
	if len(f.notifier.notifiedNetworks) != 2 {
		t.Errorf("notified %d times, want 2", len(f.notifier.notifiedNetworks))
	}
}

func TestListDNSRecords(t *testing.T) {
	f := newRecordsFixture(t)
	f.create(t, network.DNSRecordRequest{Name: "@", Type: "MX", Value: "10 mail.example.com"})
	f.create(t, network.DNSRecordRequest{Zone: "example.com", Name: "*.apps", Type: "A", Value: "10.0.0.1"})

	records, err := f.service.ListDNSRecords(context.Background(), "net1")
	if err != nil {
		t.Fatalf("ListDNSRecords() error = %v", err)
	}
	fqdns := map[string]bool{}
	for _, r := range records {
		fqdns[r.FQDN] = true
	}
	if len(records) != 2 || !fqdns["corp.internal"] || !fqdns["*.apps.example.com"] {
		t.Errorf("listed FQDNs = %v", fqdns)
	}

	if _, err := f.service.ListDNSRecords(context.Background(), "missing"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("ListDNSRecords() of a missing network error = %v, want not found", err)
	}

	// The combined view of the network's names has them too.
	all, err := f.service.GetNetworkDNSRecords(context.Background(), "net1")
	if err != nil {
		t.Fatalf("GetNetworkDNSRecords() error = %v", err)
	}
	kinds := map[string]int{}
	for _, r := range all {
		kinds[r.Type]++
		if r.Type == "record" && r.FQDN == "corp.internal" && (r.RecordType != "MX" || r.Value != "10 mail.example.com.") {
			t.Errorf("combined record = %+v", r)
		}
	}
	if kinds["peer"] != 1 || kinds["route"] != 1 || kinds["record"] != 2 {
		t.Errorf("combined records by kind = %v, want 1 peer, 1 route, 2 records", kinds)
	}
}

func TestDNSRecordsWithoutRepository(t *testing.T) {
	s := NewService(newMockDNSRepository(), newMockRouteRepository(), newMockPeerRepository())
	if _, err := s.ListDNSRecords(context.Background(), "net1"); err == nil {
		t.Error("ListDNSRecords() without a repository succeeded")
	}
}
