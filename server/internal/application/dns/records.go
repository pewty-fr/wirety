package dns

import (
	"context"
	"errors"
	"fmt"

	"wirety/internal/domain/network"

	"github.com/google/uuid"
)

// The DNS records of a network: records of any type, in any zone, that the
// jump peers answer in place of the public DNS (see network.DNSRecord).

// errNoRecordRepository is returned when the server keeps no DNS records.
var errNoRecordRepository = errors.New("DNS records require a database")

// SetRecordRepository sets where the network's DNS records are stored.
func (s *Service) SetRecordRepository(repo network.DNSRecordRepository) {
	s.recordRepo = repo
}

// ListDNSRecords returns the DNS records of a network, oldest first.
func (s *Service) ListDNSRecords(ctx context.Context, networkID string) ([]*network.DNSRecord, error) {
	if s.recordRepo == nil {
		return nil, errNoRecordRepository
	}
	net, err := s.peerRepo.GetNetwork(ctx, networkID)
	if err != nil {
		return nil, fmt.Errorf("network %s: %w", networkID, err)
	}
	records, err := s.recordRepo.ListDNSRecords(ctx, networkID)
	if err != nil {
		return nil, fmt.Errorf("failed to list DNS records: %w", err)
	}
	for _, r := range records {
		r.FQDN = network.DNSRecordFQDN(r.Zone, r.Name, net.GetDomain())
	}
	return records, nil
}

// GetDNSRecord returns a DNS record of a network.
func (s *Service) GetDNSRecord(ctx context.Context, networkID, recordID string) (*network.DNSRecord, error) {
	if s.recordRepo == nil {
		return nil, errNoRecordRepository
	}
	net, err := s.peerRepo.GetNetwork(ctx, networkID)
	if err != nil {
		return nil, fmt.Errorf("network %s: %w", networkID, err)
	}
	record, err := s.recordRepo.GetDNSRecord(ctx, networkID, recordID)
	if err != nil {
		return nil, err
	}
	record.FQDN = network.DNSRecordFQDN(record.Zone, record.Name, net.GetDomain())
	return record, nil
}

// CreateDNSRecord declares a DNS record in a network and pushes it to the jump
// peers.
func (s *Service) CreateDNSRecord(ctx context.Context, networkID string, req *network.DNSRecordRequest) (*network.DNSRecord, error) {
	if s.recordRepo == nil {
		return nil, errNoRecordRepository
	}
	net, err := s.peerRepo.GetNetwork(ctx, networkID)
	if err != nil {
		return nil, fmt.Errorf("network %s: %w", networkID, err)
	}
	record := &network.DNSRecord{ID: uuid.New().String(), NetworkID: networkID}
	if err := s.applyDNSRecordRequest(ctx, net, record, req); err != nil {
		return nil, err
	}
	if err := s.recordRepo.CreateDNSRecord(ctx, record); err != nil {
		return nil, fmt.Errorf("failed to create DNS record: %w", err)
	}
	s.notifyJumpPeers(networkID)
	return record, nil
}

// UpdateDNSRecord replaces a DNS record of a network and pushes it to the jump
// peers.
func (s *Service) UpdateDNSRecord(ctx context.Context, networkID, recordID string, req *network.DNSRecordRequest) (*network.DNSRecord, error) {
	if s.recordRepo == nil {
		return nil, errNoRecordRepository
	}
	net, err := s.peerRepo.GetNetwork(ctx, networkID)
	if err != nil {
		return nil, fmt.Errorf("network %s: %w", networkID, err)
	}
	stored, err := s.recordRepo.GetDNSRecord(ctx, networkID, recordID)
	if err != nil {
		return nil, err
	}
	// Changes go to a copy: a rejected update must leave the stored record as is.
	record := *stored
	if err := s.applyDNSRecordRequest(ctx, net, &record, req); err != nil {
		return nil, err
	}
	if err := s.recordRepo.UpdateDNSRecord(ctx, &record); err != nil {
		return nil, fmt.Errorf("failed to update DNS record: %w", err)
	}
	s.notifyJumpPeers(networkID)
	return &record, nil
}

// DeleteDNSRecord deletes a DNS record of a network and removes it from the
// jump peers.
func (s *Service) DeleteDNSRecord(ctx context.Context, networkID, recordID string) error {
	if s.recordRepo == nil {
		return errNoRecordRepository
	}
	if err := s.recordRepo.DeleteDNSRecord(ctx, networkID, recordID); err != nil {
		return err
	}
	s.notifyJumpPeers(networkID)
	return nil
}

// applyDNSRecordRequest checks the request and sets it on the record.
func (s *Service) applyDNSRecordRequest(ctx context.Context, net *network.Network, record *network.DNSRecord, req *network.DNSRecordRequest) error {
	norm, err := req.Normalize(net.GetDomain())
	if err != nil {
		return fmt.Errorf("validation failed: %w", err)
	}
	// The network's own zone, spelt out, is stored as the empty zone so that
	// the record follows the network when it is renamed.
	if norm.Zone == net.GetDomain() {
		norm.Zone = ""
	}
	record.Zone = norm.Zone
	record.Name = norm.Name
	record.Type = norm.Type
	record.Value = norm.Value
	record.TTL = norm.TTL
	record.FQDN = network.DNSRecordFQDN(record.Zone, record.Name, net.GetDomain())
	return s.checkDNSRecordConflicts(ctx, net, record)
}

// checkDNSRecordConflicts refuses a record that is already declared, and the
// records a CNAME cannot live with: a name with a CNAME has no other record,
// including the address of a peer or of a route DNS mapping.
func (s *Service) checkDNSRecordConflicts(ctx context.Context, net *network.Network, record *network.DNSRecord) error {
	others, err := s.recordRepo.ListDNSRecords(ctx, net.ID)
	if err != nil {
		return fmt.Errorf("failed to list DNS records: %w", err)
	}
	isCNAME := record.Type == "CNAME"
	for _, o := range others {
		if o.ID == record.ID || network.DNSRecordFQDN(o.Zone, o.Name, net.GetDomain()) != record.FQDN {
			continue
		}
		switch {
		case o.Type == record.Type && o.Value == record.Value:
			return fmt.Errorf("this DNS record already exists: %s %s %s", record.FQDN, record.Type, record.Value)
		case isCNAME:
			return fmt.Errorf("%s already has a record of type %s: a name with a CNAME record cannot have any other record", record.FQDN, o.Type)
		case o.Type == "CNAME":
			return fmt.Errorf("%s has a CNAME record: a name with a CNAME record cannot have any other record", record.FQDN)
		}
	}
	if !isCNAME {
		return nil
	}

	// The addresses the jump peers serve for peers and route DNS mappings.
	peers, err := s.peerRepo.ListPeers(ctx, net.ID)
	if err != nil {
		return fmt.Errorf("failed to list peers: %w", err)
	}
	for _, p := range peers {
		if network.DNSLabel(p.Name)+"."+net.GetDomain() == record.FQDN {
			return fmt.Errorf("%s is the name of peer %s: a name with a CNAME record cannot have any other record", record.FQDN, p.Name)
		}
	}
	mappings, err := s.dnsRepo.GetNetworkDNSMappings(ctx, net.ID)
	if err != nil {
		return fmt.Errorf("failed to list DNS mappings: %w", err)
	}
	for _, m := range mappings {
		if m.ServedFQDN(net) == record.FQDN {
			return fmt.Errorf("%s already has the address of a route: a name with a CNAME record cannot have any other record", record.FQDN)
		}
	}
	return nil
}

// notifyJumpPeers pushes the network's DNS configuration to its connected
// agents.
func (s *Service) notifyJumpPeers(networkID string) {
	if s.wsNotifier != nil {
		s.wsNotifier.NotifyNetworkPeers(networkID)
	}
}
