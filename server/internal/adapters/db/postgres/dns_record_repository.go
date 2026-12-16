package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"wirety/internal/domain/network"

	"github.com/lib/pq"
)

// The DNS records of networks (network.DNSRecordRepository), stored in the
// dns_records table next to the route DNS mappings.

const dnsRecordColumns = "id, network_id, zone, name, type, value, ttl, created_at, updated_at"

func scanDNSRecord(s interface{ Scan(...interface{}) error }, r *network.DNSRecord) error {
	var ttl int64
	if err := s.Scan(&r.ID, &r.NetworkID, &r.Zone, &r.Name, &r.Type, &r.Value, &ttl, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return err
	}
	r.TTL = uint32(ttl)
	return nil
}

// errDuplicateDNSRecord is returned when the same zone, name, type and value
// are already declared in the network.
var errDuplicateDNSRecord = errors.New("this DNS record already exists in the network")

// CreateDNSRecord stores a new DNS record.
func (r *DNSRepository) CreateDNSRecord(ctx context.Context, record *network.DNSRecord) error {
	now := time.Now()
	record.CreatedAt = now
	record.UpdatedAt = now
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO dns_records (`+dnsRecordColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, record.ID, record.NetworkID, record.Zone, record.Name, record.Type, record.Value, int64(record.TTL), record.CreatedAt, record.UpdatedAt)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			return errDuplicateDNSRecord
		}
		if errors.As(err, &pqErr) && pqErr.Code == "23503" {
			return fmt.Errorf("network not found")
		}
		return fmt.Errorf("create DNS record: %w", err)
	}
	return nil
}

// GetDNSRecord returns a DNS record of a network.
func (r *DNSRepository) GetDNSRecord(ctx context.Context, networkID, recordID string) (*network.DNSRecord, error) {
	var record network.DNSRecord
	row := r.db.QueryRowContext(ctx, `
		SELECT `+dnsRecordColumns+`
		FROM dns_records
		WHERE id = $1 AND network_id = $2
	`, recordID, networkID)
	if err := scanDNSRecord(row, &record); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("DNS record not found")
		}
		return nil, fmt.Errorf("get DNS record: %w", err)
	}
	return &record, nil
}

// UpdateDNSRecord replaces the zone, name, type, value and TTL of a record.
func (r *DNSRepository) UpdateDNSRecord(ctx context.Context, record *network.DNSRecord) error {
	record.UpdatedAt = time.Now()
	res, err := r.db.ExecContext(ctx, `
		UPDATE dns_records
		SET zone = $3, name = $4, type = $5, value = $6, ttl = $7, updated_at = $8
		WHERE id = $1 AND network_id = $2
	`, record.ID, record.NetworkID, record.Zone, record.Name, record.Type, record.Value, int64(record.TTL), record.UpdatedAt)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			return errDuplicateDNSRecord
		}
		return fmt.Errorf("update DNS record: %w", err)
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return fmt.Errorf("DNS record not found")
	}
	return nil
}

// DeleteDNSRecord deletes a DNS record of a network.
func (r *DNSRepository) DeleteDNSRecord(ctx context.Context, networkID, recordID string) error {
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM dns_records WHERE id = $1 AND network_id = $2
	`, recordID, networkID)
	if err != nil {
		return fmt.Errorf("delete DNS record: %w", err)
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return fmt.Errorf("DNS record not found")
	}
	return nil
}

// ListDNSRecords returns the DNS records of a network, oldest first.
func (r *DNSRepository) ListDNSRecords(ctx context.Context, networkID string) ([]*network.DNSRecord, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+dnsRecordColumns+`
		FROM dns_records
		WHERE network_id = $1
		ORDER BY created_at ASC, id ASC
	`, networkID)
	if err != nil {
		return nil, fmt.Errorf("list DNS records: %w", err)
	}
	defer func() { _ = rows.Close() }()

	records := make([]*network.DNSRecord, 0)
	for rows.Next() {
		var record network.DNSRecord
		if err := scanDNSRecord(rows, &record); err != nil {
			return nil, fmt.Errorf("scan DNS record: %w", err)
		}
		records = append(records, &record)
	}
	return records, rows.Err()
}
