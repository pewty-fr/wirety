package dnsadapter

import (
	"net"
	"strings"
	"sync"
	"testing"

	dom "wirety/agent/internal/domain/dns"

	"github.com/miekg/dns"
)

// fakeUpstream is a DNS server on localhost standing for the upstream servers:
// it answers every A question with 203.0.113.1, every TXT question with
// "upstream", NXDOMAIN for names under "missing.test", and records what it
// was asked.
type fakeUpstream struct {
	addr string
	mu   sync.Mutex
	asks []string // "name TYPE"
}

func startFakeUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	u := &fakeUpstream{addr: pc.LocalAddr().String()}
	started := make(chan struct{})
	srv := &dns.Server{PacketConn: pc, NotifyStartedFunc: func() { close(started) }}
	srv.Handler = dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		q := r.Question[0]
		u.mu.Lock()
		u.asks = append(u.asks, strings.ToLower(q.Name)+" "+dns.TypeToString[q.Qtype])
		u.mu.Unlock()
		m := new(dns.Msg)
		m.SetReply(r)
		switch {
		case strings.HasSuffix(strings.ToLower(q.Name), "missing.test."):
			m.Rcode = dns.RcodeNameError
		case q.Qtype == dns.TypeA:
			m.Answer = append(m.Answer, &dns.A{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 300}, A: net.ParseIP("203.0.113.1")})
		case q.Qtype == dns.TypeTXT:
			m.Answer = append(m.Answer, &dns.TXT{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 300}, Txt: []string{"upstream"}})
		}
		_ = w.WriteMsg(m)
	})
	go func() { _ = srv.ActivateAndServe() }()
	<-started
	t.Cleanup(func() { _ = srv.Shutdown() })
	return u
}

func (u *fakeUpstream) asked() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.asks...)
}

// recordsServer is the DNS server of a jump peer in network "corp.internal"
// with peer "laptop" (10.8.0.2, fd00::2), forwarding to a fake upstream.
func recordsServer(t *testing.T, records ...dom.DNSRecord) (*Server, *fakeUpstream) {
	t.Helper()
	u := startFakeUpstream(t)
	s := NewServer("corp.internal", []dom.DNSPeer{{Name: "laptop", IP: "10.8.0.2", IPv6: "fd00::2"}})
	s.SetUpstreamServers([]string{u.addr})
	s.SetRecords(records)
	return s, u
}

func ask(t *testing.T, s *Server, name string, qtype uint16) *dns.Msg {
	t.Helper()
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	w := &mockResponseWriter{}
	s.handleDNS(w, m)
	if w.msg == nil {
		t.Fatalf("no answer to %s %s", name, dns.TypeToString[qtype])
	}
	return w.msg
}

// answers lists an answer section as "name TYPE data" lines.
func answers(m *dns.Msg) []string {
	var out []string
	for _, rr := range m.Answer {
		f := strings.SplitN(rr.String(), "\t", 5)
		out = append(out, f[0]+" "+f[3]+" "+f[4])
	}
	return out
}

func assertAnswers(t *testing.T, m *dns.Msg, want ...string) {
	t.Helper()
	got := answers(m)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("answers =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestRecordsOverrideAPublicName(t *testing.T) {
	s, u := recordsServer(t, dom.DNSRecord{Name: "git.example.com", Type: "A", TTL: 60, Value: "10.0.0.5"})

	m := ask(t, s, "git.example.com", dns.TypeA)
	assertAnswers(t, m, "git.example.com. A 10.0.0.5")
	if !m.RecursionAvailable || m.Rcode != dns.RcodeSuccess {
		t.Errorf("flags: recursion available %v, rcode %d", m.RecursionAvailable, m.Rcode)
	}
	// Case does not matter.
	assertAnswers(t, ask(t, s, "GIT.Example.COM", dns.TypeA), "GIT.Example.COM. A 10.0.0.5")

	// The other address family is empty rather than the public address.
	m = ask(t, s, "git.example.com", dns.TypeAAAA)
	if len(m.Answer) != 0 || m.Rcode != dns.RcodeSuccess {
		t.Errorf("AAAA answer = %v, rcode %d; want an empty answer", answers(m), m.Rcode)
	}
	if len(u.asked()) != 0 {
		t.Errorf("the upstream was asked %v", u.asked())
	}

	// Types not declared, and the other names of the zone, go upstream.
	assertAnswers(t, ask(t, s, "git.example.com", dns.TypeTXT), `git.example.com. TXT "upstream"`)
	assertAnswers(t, ask(t, s, "www.example.com", dns.TypeA), "www.example.com. A 203.0.113.1")
	if got := u.asked(); strings.Join(got, ",") != "git.example.com. TXT,www.example.com. A" {
		t.Errorf("the upstream was asked %v", got)
	}
}

func TestRecordsOfAnyType(t *testing.T) {
	s, _ := recordsServer(t,
		dom.DNSRecord{Name: "example.com", Type: "MX", TTL: 300, Value: "10 mail.example.com."},
		dom.DNSRecord{Name: "example.com", Type: "MX", TTL: 300, Value: "20 backup.example.com."},
		dom.DNSRecord{Name: "_dmarc.example.com", Type: "TXT", TTL: 60, Value: `"v=DMARC1; p=none"`},
		dom.DNSRecord{Name: "_sip._tcp.example.com", Type: "SRV", TTL: 60, Value: "10 5 5060 sip.example.com."},
		dom.DNSRecord{Name: "x.example.com", Type: "TYPE65534", TTL: 60, Value: `\# 2 abcd`},
	)
	assertAnswers(t, ask(t, s, "example.com", dns.TypeMX),
		"example.com. MX 10 mail.example.com.", "example.com. MX 20 backup.example.com.")
	assertAnswers(t, ask(t, s, "_dmarc.example.com", dns.TypeTXT), `_dmarc.example.com. TXT "v=DMARC1; p=none"`)
	assertAnswers(t, ask(t, s, "_sip._tcp.example.com", dns.TypeSRV), "_sip._tcp.example.com. SRV 10 5 5060 sip.example.com.")
	assertAnswers(t, ask(t, s, "x.example.com", 65534), `x.example.com. TYPE65534 \# 2 abcd`)
	// An MX record does not hide the zone's public address.
	assertAnswers(t, ask(t, s, "example.com", dns.TypeA), "example.com. A 203.0.113.1")
}

func TestRecordWildcards(t *testing.T) {
	s, _ := recordsServer(t,
		dom.DNSRecord{Name: "*.apps.example.com", Type: "A", TTL: 60, Value: "10.0.0.7"},
		dom.DNSRecord{Name: "admin.apps.example.com", Type: "TXT", TTL: 60, Value: `"own data"`},
	)
	assertAnswers(t, ask(t, s, "shop.apps.example.com", dns.TypeA), "shop.apps.example.com. A 10.0.0.7")
	// One label only.
	assertAnswers(t, ask(t, s, "a.shop.apps.example.com", dns.TypeA), "a.shop.apps.example.com. A 203.0.113.1")
	// A name with data of its own is not covered by the wildcard.
	assertAnswers(t, ask(t, s, "admin.apps.example.com", dns.TypeA), "admin.apps.example.com. A 203.0.113.1")
}

func TestRecordCNAMEs(t *testing.T) {
	s, u := recordsServer(t,
		dom.DNSRecord{Name: "git.example.com", Type: "CNAME", TTL: 60, Value: "lb.corp.internal."},
		dom.DNSRecord{Name: "lb.corp.internal", Type: "A", TTL: 60, Value: "10.0.0.9"},
		dom.DNSRecord{Name: "docs.example.com", Type: "CNAME", TTL: 60, Value: "pages.example.net."},
		dom.DNSRecord{Name: "gone.example.com", Type: "CNAME", TTL: 60, Value: "x.missing.test."},
		dom.DNSRecord{Name: "a.loop.test", Type: "CNAME", TTL: 60, Value: "b.loop.test."},
		dom.DNSRecord{Name: "b.loop.test", Type: "CNAME", TTL: 60, Value: "a.loop.test."},
		dom.DNSRecord{Name: "me.example.com", Type: "CNAME", TTL: 60, Value: "laptop.corp.internal."},
	)
	// A local target.
	assertAnswers(t, ask(t, s, "git.example.com", dns.TypeA),
		"git.example.com. CNAME lb.corp.internal.", "lb.corp.internal. A 10.0.0.9")
	// A peer as the target.
	assertAnswers(t, ask(t, s, "me.example.com", dns.TypeAAAA),
		"me.example.com. CNAME laptop.corp.internal.", "laptop.corp.internal. AAAA fd00::2")
	// A target the upstream servers resolve.
	assertAnswers(t, ask(t, s, "docs.example.com", dns.TypeA),
		"docs.example.com. CNAME pages.example.net.", "pages.example.net. A 203.0.113.1")
	// A target that does not exist.
	m := ask(t, s, "gone.example.com", dns.TypeA)
	assertAnswers(t, m, "gone.example.com. CNAME x.missing.test.")
	if m.Rcode != dns.RcodeNameError {
		t.Errorf("rcode = %d, want NXDOMAIN", m.Rcode)
	}
	// Asked for the CNAME itself: not followed.
	assertAnswers(t, ask(t, s, "docs.example.com", dns.TypeCNAME), "docs.example.com. CNAME pages.example.net.")
	// A loop ends.
	m = ask(t, s, "a.loop.test", dns.TypeA)
	if n := len(m.Answer); n == 0 || n > maxCNAMEChain+2 {
		t.Errorf("a CNAME loop gave %d answers", n)
	}
	for _, q := range u.asked() {
		if strings.Contains(q, "loop.test") {
			t.Errorf("a CNAME loop went upstream: %s", q)
		}
	}
}

func TestRecordsTakePrecedenceOverPeerAddresses(t *testing.T) {
	s, _ := recordsServer(t, dom.DNSRecord{Name: "laptop.corp.internal", Type: "A", TTL: 60, Value: "10.0.0.50"})
	assertAnswers(t, ask(t, s, "laptop.corp.internal", dns.TypeA), "laptop.corp.internal. A 10.0.0.50")
	// The peer's IPv6 address is still served.
	assertAnswers(t, ask(t, s, "laptop.corp.internal", dns.TypeAAAA), "laptop.corp.internal. AAAA fd00::2")
}

func TestSetRecordsSkipsWhatDoesNotParse(t *testing.T) {
	s, _ := recordsServer(t,
		dom.DNSRecord{Name: "bad.example.com", Type: "A", TTL: 60, Value: "not-an-address"},
		dom.DNSRecord{Name: "evil.example.com", Type: "TXT", TTL: 60, Value: "x\n$INCLUDE /etc/passwd"},
		dom.DNSRecord{Name: "good.example.com", Type: "A", TTL: 60, Value: "10.0.0.1"},
	)
	assertAnswers(t, ask(t, s, "good.example.com", dns.TypeA), "good.example.com. A 10.0.0.1")
	assertAnswers(t, ask(t, s, "bad.example.com", dns.TypeA), "bad.example.com. A 203.0.113.1")
	if len(s.records) != 1 {
		t.Errorf("kept %d names, want 1", len(s.records))
	}

	// New records replace the old ones.
	s.SetRecords(nil)
	assertAnswers(t, ask(t, s, "good.example.com", dns.TypeA), "good.example.com. A 203.0.113.1")
}

// Unauthenticated peers get the declared records like the peer names, and the
// zone of a public record is not intercepted for them: only the network's own
// names are.
func TestRecordsForUnauthenticatedPeers(t *testing.T) {
	s, _ := recordsServer(t, dom.DNSRecord{Name: "git.example.com", Type: "A", TTL: 60, Value: "10.0.0.5"})
	s.Update("corp.internal", []dom.DNSPeer{
		{Name: "laptop", IP: "10.8.0.2"},
		{Name: "nas.corp.internal", IP: "192.168.1.10"},
	})
	s.SetCaptivePortalIP("10.8.0.1")
	s.SetAuthChecker(func(string) bool { return false })

	from := &net.UDPAddr{IP: net.ParseIP("10.8.0.2"), Port: 5353}
	query := func(name string) *dns.Msg {
		m := new(dns.Msg)
		m.SetQuestion(dns.Fqdn(name), dns.TypeA)
		w := &mockResponseWriter{remoteAddr: from}
		s.handleDNS(w, m)
		return w.msg
	}
	assertAnswers(t, query("git.example.com"), "git.example.com. A 10.0.0.5")
	assertAnswers(t, query("www.example.com"), "www.example.com. A 203.0.113.1")
	// An unknown name of the network's own zone still goes to the portal.
	assertAnswers(t, query("typo.corp.internal"), "typo.corp.internal. A 10.8.0.1")
}

func TestLocalAnswersFitTheClientBuffer(t *testing.T) {
	var records []dom.DNSRecord
	for i := 0; i < 40; i++ {
		records = append(records, dom.DNSRecord{Name: "big.example.com", Type: "TXT", TTL: 60, Value: `"` + strings.Repeat("x", 40) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `"`})
	}
	s, _ := recordsServer(t, records...)

	m := ask(t, s, "big.example.com", dns.TypeTXT) // no EDNS: 512 bytes
	if !m.Truncated || m.Len() > dns.MinMsgSize {
		t.Errorf("without EDNS: truncated %v, %d bytes", m.Truncated, m.Len())
	}

	q := new(dns.Msg)
	q.SetQuestion("big.example.com.", dns.TypeTXT)
	q.SetEdns0(4096, false)
	w := &mockResponseWriter{}
	s.handleDNS(w, q)
	if w.msg.Truncated || len(w.msg.Answer) != 40 {
		t.Errorf("with EDNS 4096: truncated %v, %d answers", w.msg.Truncated, len(w.msg.Answer))
	}
}
