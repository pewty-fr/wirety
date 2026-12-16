-- DNS records of any type, in any zone, that the DNS servers of a network's
-- jump peers answer in place of the public DNS.  Unlike dns_mappings (an
-- address behind a route, in the network's own zone), a record belongs to the
-- network itself.  An empty zone is the network's own zone.
CREATE TABLE IF NOT EXISTS dns_records (
    id TEXT PRIMARY KEY,
    network_id TEXT NOT NULL REFERENCES networks(id) ON DELETE CASCADE,
    zone TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL,
    type TEXT NOT NULL,
    value TEXT NOT NULL,
    ttl INTEGER NOT NULL DEFAULT 60 CHECK (ttl >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_dns_records_network_id ON dns_records(network_id);

-- The same record cannot be declared twice.  The value is hashed: a long TXT
-- value would not fit in an index entry.
CREATE UNIQUE INDEX IF NOT EXISTS idx_dns_records_unique
    ON dns_records(network_id, zone, name, type, md5(value));
