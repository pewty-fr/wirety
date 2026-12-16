package dnsadapter

import (
	"fmt"
	"net"
	"strings"

	dom "wirety/agent/internal/domain/dns"

	"github.com/miekg/dns"
	"github.com/rs/zerolog/log"
)

// Local names: the peers, the route DNS mappings, and the records of any type,
// in any zone, that the server pushes.  They are answered here in place of the
// upstream servers, which still resolve every other name, including the other
// names of a zone one of these records lives in.

// maxCNAMEChain bounds how many CNAME records are followed for one query, so
// that a loop of CNAME records ends.
const maxCNAMEChain = 8

// SetRecords replaces the records of any type served in place of the upstream
// servers.  A record that does not parse is skipped and logged: the server
// checks them, so this only happens with a type this agent does not know.
func (s *Server) SetRecords(records []dom.DNSRecord) {
	byOwner := make(map[string][]dns.RR, len(records))
	count := 0
	for _, r := range records {
		rr, err := parseRecord(r)
		if err != nil {
			log.Warn().Err(err).Str("name", r.Name).Str("type", r.Type).Msg("DNS: skipping a record that does not parse")
			continue
		}
		owner := strings.ToLower(strings.TrimSuffix(rr.Header().Name, "."))
		byOwner[owner] = append(byOwner[owner], rr)
		count++
	}

	s.mu.Lock()
	s.records = byOwner
	s.mu.Unlock()

	log.Info().Int("record_count", count).Int("name_count", len(byOwner)).Msg("DNS records updated")
}

// parseRecord reads a record the way a zone file line would be read.
func parseRecord(r dom.DNSRecord) (dns.RR, error) {
	if r.Name == "" || r.Type == "" || strings.TrimSpace(r.Value) == "" {
		return nil, fmt.Errorf("incomplete record")
	}
	// One line only: a line break could start another record or a directive.
	if strings.ContainsAny(r.Name+r.Type+r.Value, "\n\r") {
		return nil, fmt.Errorf("record on several lines")
	}
	rr, err := dns.NewRR(fmt.Sprintf("%s %d IN %s %s", dns.Fqdn(r.Name), r.TTL, r.Type, r.Value))
	if err != nil {
		return nil, err
	}
	if rr == nil {
		return nil, fmt.Errorf("empty record")
	}
	return rr, nil
}

// localNode is what this server knows about one owner name.
type localNode struct {
	// ipv4 and ipv6 are the addresses of a peer or route DNS mapping.
	ipv4, ipv6 string
	// records are the records pushed by the server.
	records []dns.RR
}

// lookupNode returns the local data for a name: the data of the name itself
// when it has any, otherwise that of the wildcard covering it.  As in RFC 4592
// a wildcard covers exactly one label ("*.example.com" covers
// "a.example.com", not "a.b.example.com"), and does not apply to a name that
// has data of its own.
func (s *Server) lookupNode(name string) (localNode, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if node, ok := s.nodeAtLocked(name); ok {
		return node, true
	}
	if i := strings.IndexByte(name, '.'); i > 0 {
		return s.nodeAtLocked("*" + name[i:])
	}
	return localNode{}, false
}

// nodeAtLocked returns the data of exactly this owner name.  s.mu is held.
func (s *Server) nodeAtLocked(owner string) (localNode, bool) {
	node := localNode{records: s.records[owner]}
	for _, p := range s.peers {
		fqdn := p.Name // route DNS mappings come fully qualified
		if !strings.Contains(fqdn, ".") {
			fqdn = p.Name + "." + s.domain
		}
		if strings.EqualFold(fqdn, owner) {
			node.ipv4, node.ipv6 = p.IP, p.IPv6
			break
		}
	}
	return node, node.ipv4 != "" || node.ipv6 != "" || len(node.records) > 0
}

// answerLocal answers a question from the local names, and reports whether it
// did.  When it did not, the question goes to the upstream servers.
//
// For a name that has local data:
//   - A CNAME record answers every type of question but CNAME, followed by
//     the records of its target, local or from the upstream servers.
//   - The records of the type asked are the answer.  Records pushed by the
//     server take precedence over the address of a peer or route DNS mapping.
//   - A and AAAA go together: a name with an address of one family has no
//     address of the other (an empty answer), rather than the address the
//     upstream servers know.  Otherwise an IPv6 client could reach the public
//     address of a name whose IPv4 address is overridden.
//   - The other types are not overridden: the upstream servers answer them.
func (s *Server) answerLocal(m *dns.Msg, q dns.Question, name string, depth int) bool {
	node, ok := s.lookupNode(name)
	if !ok {
		return false
	}

	var cname *dns.CNAME
	var ofType []dns.RR
	hasA, hasAAAA := node.ipv4 != "", node.ipv6 != ""
	for _, rr := range node.records {
		t := rr.Header().Rrtype
		switch t {
		case dns.TypeCNAME:
			cname = rr.(*dns.CNAME)
		case dns.TypeA:
			hasA = true
		case dns.TypeAAAA:
			hasAAAA = true
		}
		if t == q.Qtype || q.Qtype == dns.TypeANY {
			ofType = append(ofType, rr)
		}
	}

	if cname != nil && q.Qtype != dns.TypeCNAME && q.Qtype != dns.TypeANY {
		m.Answer = append(m.Answer, withOwner(cname, q.Name))
		s.followCNAME(m, cname.Target, q.Qtype, depth+1)
		return true
	}

	// The address of a peer or route mapping, unless records replace it.
	if !hasRecordOfType(ofType, dns.TypeA) && node.ipv4 != "" && (q.Qtype == dns.TypeA || q.Qtype == dns.TypeANY) {
		ofType = append(ofType, &dns.A{
			Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
			A:   net.ParseIP(node.ipv4),
		})
	}
	if !hasRecordOfType(ofType, dns.TypeAAAA) && node.ipv6 != "" && (q.Qtype == dns.TypeAAAA || q.Qtype == dns.TypeANY) {
		ofType = append(ofType, &dns.AAAA{
			Hdr:  dns.RR_Header{Name: q.Name, Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: 60},
			AAAA: net.ParseIP(node.ipv6),
		})
	}

	if len(ofType) > 0 {
		for _, rr := range ofType {
			m.Answer = append(m.Answer, withOwner(rr, q.Name))
		}
		return true
	}
	if (q.Qtype == dns.TypeA || q.Qtype == dns.TypeAAAA) && (hasA || hasAAAA) {
		return true // the other address family: an empty answer
	}
	return false
}

// followCNAME adds the records of a CNAME target to the answer: from the local
// names when the target is one, otherwise from the upstream servers.
func (s *Server) followCNAME(m *dns.Msg, target string, qtype uint16, depth int) {
	if depth > maxCNAMEChain {
		log.Warn().Str("target", target).Msg("DNS: too many CNAME records in a row, not following")
		return
	}
	q := dns.Question{Name: dns.Fqdn(target), Qtype: qtype, Qclass: dns.ClassINET}
	if s.answerLocal(m, q, strings.ToLower(strings.TrimSuffix(target, ".")), depth) {
		return
	}
	req := new(dns.Msg)
	req.SetQuestion(q.Name, qtype)
	resp := s.exchangeUpstream(req)
	if resp == nil {
		return // the client gets the CNAME alone, and may ask for the target
	}
	m.Answer = append(m.Answer, resp.Answer...)
	if resp.Rcode == dns.RcodeNameError {
		m.Rcode = dns.RcodeNameError
	}
}

func hasRecordOfType(rrs []dns.RR, t uint16) bool {
	for _, rr := range rrs {
		if rr.Header().Rrtype == t {
			return true
		}
	}
	return false
}

// withOwner returns a copy of a record under the name asked, which differs
// from the record's own for a wildcard.
func withOwner(rr dns.RR, name string) dns.RR {
	cp := dns.Copy(rr)
	cp.Header().Name = name
	return cp
}
