package network

import (
	"strings"
	"testing"

	"github.com/miekg/dns"
)

func TestDNSRecordRequestNormalize(t *testing.T) {
	tests := []struct {
		name string
		req  DNSRecordRequest
		want DNSRecordRequest
	}{
		{
			name: "address in the network's zone, default TTL",
			req:  DNSRecordRequest{Name: "NAS", Type: "a", Value: " 10.0.0.5 "},
			want: DNSRecordRequest{Name: "nas", Type: "A", Value: "10.0.0.5", TTL: DefaultDNSRecordTTL},
		},
		{
			name: "public zone, written with a trailing dot",
			req:  DNSRecordRequest{Zone: " Example.COM. ", Name: "git", Type: "AAAA", Value: "fd00::5", TTL: 300},
			want: DNSRecordRequest{Zone: "example.com", Name: "git", Type: "AAAA", Value: "fd00::5", TTL: 300},
		},
		{
			name: "names in the value are absolute",
			req:  DNSRecordRequest{Zone: "example.com", Name: "@", Type: "MX", Value: "10 mail.example.com"},
			want: DNSRecordRequest{Zone: "example.com", Name: "@", Type: "MX", Value: "10 mail.example.com.", TTL: DefaultDNSRecordTTL},
		},
		{
			name: "TXT without quotes is one string, semicolons included",
			req:  DNSRecordRequest{Zone: "example.com", Name: "_dmarc", Type: "TXT", Value: `v=DMARC1; p=none; rua="x\y"`},
			want: DNSRecordRequest{Zone: "example.com", Name: "_dmarc", Type: "TXT", Value: `"v=DMARC1; p=none; rua=\"x\\y\""`, TTL: DefaultDNSRecordTTL},
		},
		{
			name: "comment after a quoted TXT dropped",
			req:  DNSRecordRequest{Zone: "example.com", Name: "@", Type: "TXT", Value: `"a" "b" ; note`},
			want: DNSRecordRequest{Zone: "example.com", Name: "@", Type: "TXT", Value: `"a" "b"`, TTL: DefaultDNSRecordTTL},
		},
		{
			name: "long TXT split in strings of 255 characters",
			req:  DNSRecordRequest{Name: "dkim", Type: "TXT", Value: strings.Repeat("k", 300)},
			want: DNSRecordRequest{Name: "dkim", Type: "TXT", Value: `"` + strings.Repeat("k", 255) + `" "` + strings.Repeat("k", 45) + `"`, TTL: DefaultDNSRecordTTL},
		},
		{
			name: "quoted TXT",
			req:  DNSRecordRequest{Zone: "example.com", Name: "@", Type: "TXT", Value: `"v=spf1 -all"`},
			want: DNSRecordRequest{Zone: "example.com", Name: "@", Type: "TXT", Value: `"v=spf1 -all"`, TTL: DefaultDNSRecordTTL},
		},
		{
			name: "SRV under service labels",
			req:  DNSRecordRequest{Zone: "example.com", Name: "_sip._tcp", Type: "SRV", Value: "10 5 5060 sip.example.com."},
			want: DNSRecordRequest{Zone: "example.com", Name: "_sip._tcp", Type: "SRV", Value: "10 5 5060 sip.example.com.", TTL: DefaultDNSRecordTTL},
		},
		{
			name: "wildcard CNAME",
			req:  DNSRecordRequest{Zone: "example.com", Name: "*.apps", Type: "CNAME", Value: "ingress.example.net"},
			want: DNSRecordRequest{Zone: "example.com", Name: "*.apps", Type: "CNAME", Value: "ingress.example.net.", TTL: DefaultDNSRecordTTL},
		},
		{
			name: "type without a name, generic form",
			req:  DNSRecordRequest{Name: "x", Type: "type65534", Value: `\# 2 abcd`},
			want: DNSRecordRequest{Name: "x", Type: "TYPE65534", Value: `\# 2 abcd`, TTL: DefaultDNSRecordTTL},
		},
		{
			name: "multi-label name",
			req:  DNSRecordRequest{Zone: "corp.example", Name: "db.eu", Type: "CAA", Value: `0 issue "letsencrypt.org"`},
			want: DNSRecordRequest{Zone: "corp.example", Name: "db.eu", Type: "CAA", Value: `0 issue "letsencrypt.org"`, TTL: DefaultDNSRecordTTL},
		},
		{
			name: "@ in the value is the record's zone",
			req:  DNSRecordRequest{Zone: "example.com", Name: "www", Type: "CNAME", Value: "@"},
			want: DNSRecordRequest{Zone: "example.com", Name: "www", Type: "CNAME", Value: "example.com.", TTL: DefaultDNSRecordTTL},
		},
		{
			name: "@ in the value of a record of the network's zone",
			req:  DNSRecordRequest{Name: "@", Type: "MX", Value: "10 @"},
			want: DNSRecordRequest{Name: "@", Type: "MX", Value: "10 corp.internal.", TTL: DefaultDNSRecordTTL},
		},
		{
			name: "names in full and @ together",
			req:  DNSRecordRequest{Zone: "example.com", Name: "www", Type: "SVCB", Value: "1 @ alpn=h2"},
			want: DNSRecordRequest{Zone: "example.com", Name: "www", Type: "SVCB", Value: `1 example.com. alpn="h2"`, TTL: DefaultDNSRecordTTL},
		},
		{
			name: "a top-level name, with its trailing dot",
			req:  DNSRecordRequest{Zone: "example.com", Name: "www", Type: "CNAME", Value: "localhost."},
			want: DNSRecordRequest{Zone: "example.com", Name: "www", Type: "CNAME", Value: "localhost.", TTL: DefaultDNSRecordTTL},
		},
		{
			name: "the root",
			req:  DNSRecordRequest{Zone: "example.com", Name: "@", Type: "MX", Value: "0 ."},
			want: DNSRecordRequest{Zone: "example.com", Name: "@", Type: "MX", Value: "0 .", TTL: DefaultDNSRecordTTL},
		},
		{
			name: "text is not read for names",
			req:  DNSRecordRequest{Zone: "example.com", Name: "@", Type: "TXT", Value: `"at @ and git" "x ` + relativeNameOrigin + ` y"`},
			want: DNSRecordRequest{Zone: "example.com", Name: "@", Type: "TXT", Value: `"at @ and git" "x ` + relativeNameOrigin + ` y"`, TTL: DefaultDNSRecordTTL},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.req.Normalize("corp.internal")
			if err != nil {
				t.Fatalf("Normalize() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("Normalize() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestDNSRecordRequestNormalizeRejects(t *testing.T) {
	tests := []struct {
		name    string
		req     DNSRecordRequest
		wantErr string
	}{
		{"empty name", DNSRecordRequest{Type: "A", Value: "10.0.0.1"}, "name: cannot be empty"},
		{"absolute name", DNSRecordRequest{Zone: "example.com", Name: "git.example.com.", Type: "A", Value: "10.0.0.1"}, "without a trailing dot"},
		{"wildcard inside a label", DNSRecordRequest{Name: "a*", Type: "A", Value: "10.0.0.1"}, "whole first label"},
		{"wildcard not first", DNSRecordRequest{Name: "api.*", Type: "A", Value: "10.0.0.1"}, "whole first label"},
		{"empty label", DNSRecordRequest{Name: "a..b", Type: "A", Value: "10.0.0.1"}, "empty label"},
		{"hyphen at the end", DNSRecordRequest{Name: "nas-", Type: "A", Value: "10.0.0.1"}, "cannot start or end with a hyphen"},
		{"space in the zone", DNSRecordRequest{Zone: "exa mple.com", Name: "a", Type: "A", Value: "10.0.0.1"}, "zone:"},
		{"unknown type", DNSRecordRequest{Name: "a", Type: "FOO", Value: "x"}, "unknown record type"},
		{"empty type", DNSRecordRequest{Name: "a", Value: "x"}, "type: cannot be empty"},
		{"query type", DNSRecordRequest{Name: "a", Type: "ANY", Value: "x"}, "cannot be declared"},
		{"DNSSEC signature", DNSRecordRequest{Name: "a", Type: "RRSIG", Value: "x"}, "cannot be declared"},
		{"IPv6 in an A record", DNSRecordRequest{Name: "a", Type: "A", Value: "fd00::1"}, "not valid for a A record"},
		{"two addresses", DNSRecordRequest{Name: "a", Type: "A", Value: "10.0.0.1 10.0.0.2"}, "not valid for a A record"},
		{"empty value", DNSRecordRequest{Name: "a", Type: "TXT", Value: "  "}, "value: cannot be empty"},
		{"two lines", DNSRecordRequest{Name: "a", Type: "TXT", Value: "x\n$INCLUDE /etc/passwd"}, "one line"},
		{"value too long", DNSRecordRequest{Name: "a", Type: "TXT", Value: strings.Repeat("a", 4001)}, "cannot exceed"},
		{"TTL over a week", DNSRecordRequest{Name: "a", Type: "A", Value: "10.0.0.1", TTL: MaxDNSRecordTTL + 1}, "ttl:"},
		{"name relative to the zone", DNSRecordRequest{Zone: "example.com", Name: "www", Type: "CNAME", Value: "git"},
			`value: "git" is not a full name: write git.example.com, or git. if you do mean a top-level name`},
		{"name relative to the network's zone", DNSRecordRequest{Name: "@", Type: "MX", Value: "10 mail"},
			`"mail" is not a full name: write mail.corp.internal`},
		{"relative target of a service", DNSRecordRequest{Zone: "example.com", Name: "_sip._tcp", Type: "SRV", Value: "10 5 5060 sip"},
			`"sip" is not a full name`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.req.Normalize("corp.internal")
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Normalize() error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestDNSRecordFQDN(t *testing.T) {
	tests := []struct{ zone, name, want string }{
		{"", "nas", "nas.corp.internal"},
		{"", "@", "corp.internal"},
		{"example.com", "@", "example.com"},
		{"example.com", "*.apps", "*.apps.example.com"},
		{"example.com", "_sip._tcp", "_sip._tcp.example.com"},
	}
	for _, tt := range tests {
		if got := DNSRecordFQDN(tt.zone, tt.name, "corp.internal"); got != tt.want {
			t.Errorf("DNSRecordFQDN(%q, %q) = %q, want %q", tt.zone, tt.name, got, tt.want)
		}
	}
}

func TestDNSMappingServedFQDN(t *testing.T) {
	net := &Network{Name: "Corp", DomainSuffix: "example.org"}
	tests := []struct{ name, want string }{
		{"NAS", "nas.corp.example.org"},
		{"*", "*.corp.example.org"},
		{"*.API", "*.api.corp.example.org"},
	}
	for _, tt := range tests {
		m := &DNSMapping{Name: tt.name}
		if got := m.ServedFQDN(net); got != tt.want {
			t.Errorf("ServedFQDN(%q) = %q, want %q", tt.name, got, tt.want)
		}
	}
	if got := (&DNSMapping{Name: "nas"}).ServedFQDN(&Network{Name: "corp"}); got != "nas.corp.internal" {
		t.Errorf("ServedFQDN without a suffix = %q, want nas.corp.internal", got)
	}
}

// A text value typed without quotes is served as that very text, whatever
// characters it holds.
func TestDNSRecordRequestNormalizeQuotesText(t *testing.T) {
	for _, text := range []string{
		"v=DMARC1; p=none; rua=mailto:dmarc@example.com",
		`a "quoted" word`,
		`back\slash and \" both`,
		"v=spf1 include:_spf.example.com ~all",
	} {
		got, err := DNSRecordRequest{Name: "x", Type: "TXT", Value: text}.Normalize("corp.internal")
		if err != nil {
			t.Fatalf("Normalize(%q) error = %v", text, err)
		}
		rr, err := dns.NewRR("x. 60 IN TXT " + got.Value)
		if err != nil {
			t.Fatalf("the normalized value %q does not parse: %v", got.Value, err)
		}
		if served := wireText(t, rr); served != text {
			t.Errorf("Normalize(%q) serves %q (value %q)", text, served, got.Value)
		}
	}
}

// wireText returns the text of a TXT record as it goes on the wire: its
// length-prefixed strings, joined.
func wireText(t *testing.T, rr dns.RR) string {
	t.Helper()
	buf := make([]byte, 65535)
	end, err := dns.PackRR(rr, buf, 0, nil, false)
	if err != nil {
		t.Fatalf("pack %v: %v", rr, err)
	}
	rdata := buf[end-int(rr.Header().Rdlength) : end]
	var b strings.Builder
	for len(rdata) > 0 {
		n := int(rdata[0])
		b.Write(rdata[1 : 1+n])
		rdata = rdata[1+n:]
	}
	return b.String()
}
