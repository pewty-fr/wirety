package network

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/miekg/dns"
)

// DNSRecord is a DNS record of any type, in any zone, that the DNS servers of
// a network's jump peers answer in place of the public DNS.
//
// Unlike a DNSMapping (an address behind a route, named in the network's own
// zone), a record is not tied to a route: it can live in the network's zone or
// in any other one, public zones included, to override what the public DNS
// says about a name. Only the names that have records are answered from here;
// the other names of the zone still resolve through the upstream servers.
type DNSRecord struct {
	ID        string `json:"id"`
	NetworkID string `json:"network_id"`
	// Zone is the zone the record lives in, without a trailing dot. Empty
	// means the network's own zone (<network>.<domain suffix>), which follows
	// the network when it is renamed.
	Zone string `json:"zone"`
	// Name is relative to the zone: "@" is the zone itself, "*" or "*.x" a
	// wildcard covering one label.
	Name string `json:"name"`
	// Type is the record type, e.g. "A", "CNAME", "TXT", or "TYPE65534".
	Type string `json:"type"`
	// Value is the record data in zone file format, as the DNS servers send
	// it, e.g. "10 mail.example.com." for an MX record. Names in it are
	// absolute.
	Value string `json:"value"`
	TTL   uint32 `json:"ttl"`
	// FQDN is the name peers query, worked out from the zone and the name.
	FQDN      string    `json:"fqdn"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// DNSRecordRequest creates a record, or replaces one: every field is set again.
type DNSRecordRequest struct {
	// Zone is the zone the record lives in; leave it empty for the network's
	// own zone.
	Zone  string `json:"zone,omitempty"`
	Name  string `json:"name" binding:"required"`
	Type  string `json:"type" binding:"required"`
	Value string `json:"value" binding:"required"`
	// TTL in seconds; 0 means DefaultDNSRecordTTL.
	TTL uint32 `json:"ttl,omitempty"`
}

const (
	// DefaultDNSRecordTTL is the TTL of a record that does not give one: the
	// same as the addresses of peers and routes, so that a change reaches the
	// peers within a minute.
	DefaultDNSRecordTTL uint32 = 60
	// MaxDNSRecordTTL is one week.
	MaxDNSRecordTTL uint32 = 604800
	// ZoneApex is the name of a record on the zone itself.
	ZoneApex = "@"

	maxDNSRecordValue = 4000
)

// Record types that cannot be declared: query-only and transfer types, and
// the DNSSEC types, which would need signatures the jump peers cannot make.
var forbiddenDNSRecordTypes = map[uint16]bool{
	dns.TypeNone:   true,
	dns.TypeANY:    true,
	dns.TypeAXFR:   true,
	dns.TypeIXFR:   true,
	dns.TypeMAILA:  true,
	dns.TypeMAILB:  true,
	dns.TypeOPT:    true,
	dns.TypeTSIG:   true,
	dns.TypeTKEY:   true,
	dns.TypeRRSIG:  true,
	dns.TypeNSEC:   true,
	dns.TypeNSEC3:  true,
	dns.TypeNXNAME: true,
}

var (
	genericType = regexp.MustCompile(`^TYPE([0-9]{1,5})$`)
	// A label of a zone or a record name: letters, digits, hyphens and
	// underscores (service names such as _sip._tcp or _dmarc), not starting
	// or ending with a hyphen.
	dnsRecordLabel = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?$`)
)

// DNSRecordFQDN returns the name peers query for a record: its name in its
// zone, the network's own zone when zone is empty.
func DNSRecordFQDN(zone, name, networkZone string) string {
	if zone == "" {
		zone = networkZone
	}
	if name == ZoneApex {
		return zone
	}
	return name + "." + zone
}

// DNSLabel turns a peer or network name into the DNS label the jump peers
// serve it under: lowered, with any character other than a letter, digit or
// hyphen replaced by a hyphen.
func DNSLabel(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			out = append(out, r+'a'-'A')
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-':
			out = append(out, r)
		default:
			out = append(out, '-')
		}
	}
	if len(out) == 0 {
		return "peer"
	}
	return string(out)
}

// Normalize checks the request and returns it in the form records are stored
// in: zone and name in lower case without a trailing dot, type in upper case,
// TTL set, and the value as the DNS servers will send it (names in it made
// absolute, comments dropped), so that what is shown is what is served.
//
// networkZone is the network's own zone, the zone of a request without one:
// "@" in the value stands for the record's zone.
func (r DNSRecordRequest) Normalize(networkZone string) (DNSRecordRequest, error) {
	out := DNSRecordRequest{
		Zone: strings.TrimSuffix(strings.ToLower(strings.TrimSpace(r.Zone)), "."),
		Name: strings.ToLower(strings.TrimSpace(r.Name)),
		Type: strings.ToUpper(strings.TrimSpace(r.Type)),
		TTL:  r.TTL,
	}
	if out.Zone != "" {
		if err := validateDNSRecordZone(out.Zone); err != nil {
			return out, fmt.Errorf("zone: %w", err)
		}
	}
	if err := validateDNSRecordName(out.Name); err != nil {
		return out, fmt.Errorf("name: %w", err)
	}
	rrType, err := dnsRecordType(out.Type)
	if err != nil {
		return out, fmt.Errorf("type: %w", err)
	}
	if out.TTL == 0 {
		out.TTL = DefaultDNSRecordTTL
	}
	if out.TTL > MaxDNSRecordTTL {
		return out, fmt.Errorf("ttl: cannot exceed %d seconds (one week)", MaxDNSRecordTTL)
	}
	zone := out.Zone
	if zone == "" {
		zone = networkZone
	}
	value, err := normalizeDNSRecordValue(rrType, out.Type, r.Value, zone)
	if err != nil {
		return out, fmt.Errorf("value: %w", err)
	}
	out.Value = value
	return out, nil
}

// dnsRecordType returns the number of a record type given by its name, or in
// the generic form TYPE<number> (RFC 3597) for types without a name.
func dnsRecordType(name string) (uint16, error) {
	if name == "" {
		return 0, errors.New("cannot be empty")
	}
	t, ok := dns.StringToType[name]
	if !ok {
		m := genericType.FindStringSubmatch(name)
		if m == nil {
			return 0, fmt.Errorf("unknown record type %q (use its name, e.g. TXT, or TYPE<number>)", name)
		}
		n, err := strconv.ParseUint(m[1], 10, 16)
		if err != nil || n == 0 {
			return 0, fmt.Errorf("unknown record type %q", name)
		}
		t = uint16(n)
	}
	if forbiddenDNSRecordTypes[t] {
		return 0, fmt.Errorf("%s records cannot be declared", name)
	}
	return t, nil
}

// relativeNameOrigin is the origin values are parsed with. A name written
// without a trailing dot ends up under it, which tells it apart from a name
// written in full; ".invalid" (RFC 6761) cannot be a real zone.
const relativeNameOrigin = "relative-name.wirety.invalid."

// normalizeDNSRecordValue parses the value as the data of a record of the
// given type, in the given zone, and writes it back as the DNS servers will
// send it.
//
// Names in the value are absolute, with or without a trailing dot, unlike in
// a zone file where a name without one is relative to the zone:
// "mail.example.com" is mail.example.com., not mail.example.com.example.com.
// "@" is the record's zone. A name of one label without a trailing dot ("git")
// is refused rather than read as a top-level name: it is a name relative to
// the zone, written by mistake.
func normalizeDNSRecordValue(rrType uint16, typeName, value, zone string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", errors.New("cannot be empty")
	}
	if len(value) > maxDNSRecordValue {
		return "", fmt.Errorf("cannot exceed %d characters", maxDNSRecordValue)
	}
	// One line only: a zone file line break could start another record or a
	// directive.
	if strings.ContainsAny(value, "\n\r") {
		return "", errors.New("must be on one line")
	}
	// A text value typed without quotes is one string, semicolons included:
	// in a zone file a semicolon would start a comment, and "v=DMARC1; p=none"
	// would lose everything after "v=DMARC1".
	if (rrType == dns.TypeTXT || rrType == dns.TypeSPF) && !strings.HasPrefix(value, `"`) {
		value = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
	}
	data, err := parseDNSRecordData(rrType, typeName, value, relativeNameOrigin)
	if err != nil {
		return "", err
	}
	// The data prints as fields separated by spaces; a name is a field of its
	// own, outside quoted text.
	fields := strings.Split(data, " ")
	changed, quoted := false, false
	for i, f := range fields {
		if quoted || strings.Contains(f, `"`) {
			quoted = quoted != (unescapedQuotes(f)%2 == 1)
			continue
		}
		rel, ok := strings.CutSuffix(f, relativeNameOrigin)
		if !ok {
			continue
		}
		changed = true
		switch {
		case rel == "": // "@"
			fields[i] = zone + "."
		case dns.CountLabel(rel) < 2: // "git."
			name := strings.TrimSuffix(rel, ".")
			return "", fmt.Errorf("%q is not a full name: write %s.%s, or %s. if you do mean a top-level name", name, name, zone, name)
		default: // "mail.example.com."
			fields[i] = rel
		}
	}
	if !changed {
		return data, nil
	}
	// Parse what the servers will send once more, to print it as they will.
	return parseDNSRecordData(rrType, typeName, strings.Join(fields, " "), ".")
}

// unescapedQuotes counts the double quotes of s that are not escaped.
func unescapedQuotes(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++ // the escaped character
		case '"':
			n++
		}
	}
	return n
}

// parseDNSRecordData parses the data of a record, names without a trailing
// dot under origin, and returns it as a zone file would print it.
func parseDNSRecordData(rrType uint16, typeName, data, origin string) (string, error) {
	// The owner name does not change how the data reads.
	zp := dns.NewZoneParser(strings.NewReader("record.invalid. 60 IN "+typeName+" "+data), origin, "")
	rr, ok := zp.Next()
	if err := zp.Err(); err != nil {
		return "", fmt.Errorf("not valid for a %s record: %s", typeName, strings.TrimPrefix(err.Error(), "dns: "))
	}
	if !ok || rr == nil || rr.Header().Rrtype != rrType {
		return "", fmt.Errorf("not valid for a %s record", typeName)
	}
	// The record prints as owner, TTL, class, type and data, tab separated.
	fields := strings.SplitN(rr.String(), "\t", 5)
	if len(fields) != 5 || strings.TrimSpace(fields[4]) == "" {
		return "", fmt.Errorf("not valid for a %s record", typeName)
	}
	return fields[4], nil
}

// validateDNSRecordZone checks a zone: one or more labels, 253 characters at
// most.
func validateDNSRecordZone(zone string) error {
	if len(zone) > 253 {
		return errors.New("cannot exceed 253 characters")
	}
	for _, label := range strings.Split(zone, ".") {
		if err := validateDNSRecordLabel(label); err != nil {
			return err
		}
	}
	return nil
}

// validateDNSRecordName checks a name relative to its zone: "@" for the zone
// itself, or one or more labels, the first of which may be "*".
func validateDNSRecordName(name string) error {
	switch {
	case name == "":
		return errors.New("cannot be empty (use @ for the zone itself)")
	case name == ZoneApex:
		return nil
	case strings.HasSuffix(name, "."):
		return errors.New("give the name relative to the zone, without a trailing dot")
	case len(name) > 253:
		return errors.New("cannot exceed 253 characters")
	}
	for i, label := range strings.Split(name, ".") {
		if label == "*" && i == 0 {
			continue
		}
		if strings.Contains(label, "*") {
			return errors.New("a wildcard must be the whole first label, as in * or *.api")
		}
		if err := validateDNSRecordLabel(label); err != nil {
			return err
		}
	}
	return nil
}

func validateDNSRecordLabel(label string) error {
	switch {
	case label == "":
		return errors.New("cannot have an empty label (two dots in a row, or a leading dot)")
	case len(label) > 63:
		return fmt.Errorf("label %q exceeds 63 characters", label)
	case !dnsRecordLabel.MatchString(label):
		return fmt.Errorf("label %q can only have letters, digits, hyphens and underscores, and cannot start or end with a hyphen", label)
	}
	return nil
}
