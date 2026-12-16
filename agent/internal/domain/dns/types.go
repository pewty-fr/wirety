package dns

// DNSPeer represents minimal peer info for DNS publishing.
type DNSPeer struct {
	Name string `json:"name"`
	IP   string `json:"ip"`
	IPv6 string `json:"ipv6,omitempty"` // IPv6 WireGuard address (optional, set for dual-stack networks)
}

// DNSRecord is a DNS record of any type, in any zone, that the jump peer
// answers in place of the upstream servers.
type DNSRecord struct {
	Name  string `json:"name"` // fully qualified, without the trailing dot; may start with "*."
	Type  string `json:"type"` // e.g. "A", "CNAME", "TXT", "TYPE65534"
	TTL   uint32 `json:"ttl"`
	Value string `json:"value"` // zone file format, e.g. "10 mail.example.com."
}

// DNSConfig represents domain + peers list delivered to jump agent.
type DNSConfig struct {
	IP              string      `json:"ip"`
	Domain          string      `json:"domain"`
	Peers           []DNSPeer   `json:"peers"`
	UpstreamServers []string    `json:"upstream_servers"`  // Upstream DNS servers for forwarding
	Records         []DNSRecord `json:"records,omitempty"` // Sent by servers that have DNS records
}
