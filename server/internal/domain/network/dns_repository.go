package network

import "context"

// DNSRepository defines the interface for DNS mapping data persistence
type DNSRepository interface {
	// DNS mapping CRUD operations
	CreateDNSMapping(ctx context.Context, routeID string, mapping *DNSMapping) error
	GetDNSMapping(ctx context.Context, routeID, mappingID string) (*DNSMapping, error)
	UpdateDNSMapping(ctx context.Context, routeID string, mapping *DNSMapping) error
	DeleteDNSMapping(ctx context.Context, routeID, mappingID string) error
	ListDNSMappings(ctx context.Context, routeID string) ([]*DNSMapping, error)

	// Get all DNS mappings for a network (for DNS server configuration)
	GetNetworkDNSMappings(ctx context.Context, networkID string) ([]*DNSMapping, error)
}

// DNSRecordRepository stores the DNS records of networks: records of any type,
// in any zone (see DNSRecord).
type DNSRecordRepository interface {
	CreateDNSRecord(ctx context.Context, record *DNSRecord) error
	GetDNSRecord(ctx context.Context, networkID, recordID string) (*DNSRecord, error)
	UpdateDNSRecord(ctx context.Context, record *DNSRecord) error
	DeleteDNSRecord(ctx context.Context, networkID, recordID string) error
	ListDNSRecords(ctx context.Context, networkID string) ([]*DNSRecord, error)
}
