package network

import (
	"context"
	"errors"
	"testing"

	"wirety/internal/domain/network"
)

// stubRecordRepository lists fixed DNS records, or fails.
type stubRecordRepository struct {
	records []*network.DNSRecord
	err     error
}

func (s *stubRecordRepository) CreateDNSRecord(context.Context, *network.DNSRecord) error {
	return nil
}
func (s *stubRecordRepository) GetDNSRecord(context.Context, string, string) (*network.DNSRecord, error) {
	return nil, errors.New("not found")
}
func (s *stubRecordRepository) UpdateDNSRecord(context.Context, *network.DNSRecord) error {
	return nil
}
func (s *stubRecordRepository) DeleteDNSRecord(context.Context, string, string) error { return nil }
func (s *stubRecordRepository) ListDNSRecords(context.Context, string) ([]*network.DNSRecord, error) {
	return s.records, s.err
}

func jumpConfigService(records network.DNSRecordRepository) *Service {
	repo := newMockFullRepository()
	jump := &network.Peer{ID: "jump", Name: "jump", Address: "10.0.0.1", IsJump: true}
	repo.peers["jump"] = jump
	repo.networks["net1"] = &network.Network{
		ID: "net1", Name: "corp", CIDR: "10.0.0.0/24", DomainSuffix: "example.org",
		Peers: map[string]*network.Peer{"jump": jump},
	}
	s := &Service{
		repo:      repo,
		authRepo:  newMockAuthRepository(),
		groupRepo: newMockGroupRepository(),
		routeRepo: newMockRouteRepository(),
		dnsRepo:   newMockDNSRepository(),
	}
	if records != nil {
		s.SetDNSRecordRepository(records)
	}
	return s
}

func TestJumpDNSConfigCarriesRecords(t *testing.T) {
	s := jumpConfigService(&stubRecordRepository{records: []*network.DNSRecord{
		{Zone: "example.com", Name: "git", Type: "A", Value: "10.0.0.5", TTL: 60},
		{Zone: "", Name: "@", Type: "MX", Value: "10 mail.example.com.", TTL: 300},
		{Zone: "example.com", Name: "*.apps", Type: "CNAME", Value: "lb.example.net.", TTL: 60},
	}})
	_, dnsConfig, _, err := s.GeneratePeerConfigWithDNS(context.Background(), "net1", "jump")
	if err != nil {
		t.Fatalf("GeneratePeerConfigWithDNS() error = %v", err)
	}
	want := []DNSZoneRecord{
		{Name: "git.example.com", Type: "A", TTL: 60, Value: "10.0.0.5"},
		{Name: "corp.example.org", Type: "MX", TTL: 300, Value: "10 mail.example.com."},
		{Name: "*.apps.example.com", Type: "CNAME", TTL: 60, Value: "lb.example.net."},
	}
	if len(dnsConfig.Records) != len(want) {
		t.Fatalf("records = %+v, want %+v", dnsConfig.Records, want)
	}
	for i := range want {
		if dnsConfig.Records[i] != want[i] {
			t.Errorf("record %d = %+v, want %+v", i, dnsConfig.Records[i], want[i])
		}
	}
}

func TestJumpDNSConfigWithoutRecords(t *testing.T) {
	// No record store, or one that fails: the jump peer still gets its DNS
	// configuration, without records.
	for _, repo := range []network.DNSRecordRepository{nil, &stubRecordRepository{err: errors.New("db down")}} {
		_, dnsConfig, _, err := jumpConfigService(repo).GeneratePeerConfigWithDNS(context.Background(), "net1", "jump")
		if err != nil {
			t.Fatalf("GeneratePeerConfigWithDNS() error = %v", err)
		}
		if dnsConfig == nil || dnsConfig.Domain != "corp.example.org" || len(dnsConfig.Records) != 0 {
			t.Errorf("DNS config = %+v", dnsConfig)
		}
	}
}
