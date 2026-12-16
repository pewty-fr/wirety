package api

import (
	"context"

	"wirety/internal/application/dns"
	"wirety/internal/domain/network"
)

// DNSServiceAdapter adapts the application DNS service to the API interface
type DNSServiceAdapter struct {
	service *dns.Service
}

// NewDNSServiceAdapter creates a new DNS service adapter
func NewDNSServiceAdapter(service *dns.Service) *DNSServiceAdapter {
	return &DNSServiceAdapter{service: service}
}

// CreateDNSMapping creates a new DNS mapping
func (a *DNSServiceAdapter) CreateDNSMapping(ctx context.Context, networkID, routeID string, req *network.DNSMappingCreateRequest) (*network.DNSMapping, error) {
	return a.service.CreateDNSMapping(ctx, networkID, routeID, req)
}

// GetDNSMapping retrieves a DNS mapping by ID
func (a *DNSServiceAdapter) GetDNSMapping(ctx context.Context, routeID, mappingID string) (*network.DNSMapping, error) {
	return a.service.GetDNSMapping(ctx, routeID, mappingID)
}

// UpdateDNSMapping updates an existing DNS mapping
func (a *DNSServiceAdapter) UpdateDNSMapping(ctx context.Context, networkID, routeID, mappingID string, req *network.DNSMappingUpdateRequest) (*network.DNSMapping, error) {
	return a.service.UpdateDNSMapping(ctx, networkID, routeID, mappingID, req)
}

// DeleteDNSMapping deletes a DNS mapping
func (a *DNSServiceAdapter) DeleteDNSMapping(ctx context.Context, networkID, routeID, mappingID string) error {
	return a.service.DeleteDNSMapping(ctx, networkID, routeID, mappingID)
}

// ListDNSMappings lists all DNS mappings for a route
func (a *DNSServiceAdapter) ListDNSMappings(ctx context.Context, networkID, routeID string) ([]*network.DNSMapping, error) {
	return a.service.ListDNSMappings(ctx, networkID, routeID)
}

// GetNetworkDNSRecords combines peer and route DNS records
func (a *DNSServiceAdapter) GetNetworkDNSRecords(ctx context.Context, networkID string) ([]DNSRecord, error) {
	records, err := a.service.GetNetworkDNSRecords(ctx, networkID)
	if err != nil {
		return nil, err
	}

	// Convert dns.DNSRecord to api.DNSRecord
	apiRecords := make([]DNSRecord, len(records))
	for i, record := range records {
		apiRecords[i] = DNSRecord{
			Name:        record.Name,
			IPAddress:   record.IPAddress,
			IPv6Address: record.IPv6Address,
			FQDN:        record.FQDN,
			Type:        record.Type,
			RecordType:  record.RecordType,
			Value:       record.Value,
			TTL:         record.TTL,
		}
	}

	return apiRecords, nil
}

// SetWebSocketNotifier makes DNS changes reach the connected agents.
func (a *DNSServiceAdapter) SetWebSocketNotifier(notifier *WebSocketManager) {
	a.service.SetWebSocketNotifier(notifier)
}

// ListZoneRecords lists the DNS records of any type of a network
func (a *DNSServiceAdapter) ListZoneRecords(ctx context.Context, networkID string) ([]*network.DNSRecord, error) {
	return a.service.ListDNSRecords(ctx, networkID)
}

// GetZoneRecord returns a DNS record of any type of a network
func (a *DNSServiceAdapter) GetZoneRecord(ctx context.Context, networkID, recordID string) (*network.DNSRecord, error) {
	return a.service.GetDNSRecord(ctx, networkID, recordID)
}

// CreateZoneRecord declares a DNS record of any type in a network
func (a *DNSServiceAdapter) CreateZoneRecord(ctx context.Context, networkID string, req *network.DNSRecordRequest) (*network.DNSRecord, error) {
	return a.service.CreateDNSRecord(ctx, networkID, req)
}

// UpdateZoneRecord replaces a DNS record of any type of a network
func (a *DNSServiceAdapter) UpdateZoneRecord(ctx context.Context, networkID, recordID string, req *network.DNSRecordRequest) (*network.DNSRecord, error) {
	return a.service.UpdateDNSRecord(ctx, networkID, recordID, req)
}

// DeleteZoneRecord deletes a DNS record of any type of a network
func (a *DNSServiceAdapter) DeleteZoneRecord(ctx context.Context, networkID, recordID string) error {
	return a.service.DeleteDNSRecord(ctx, networkID, recordID)
}
