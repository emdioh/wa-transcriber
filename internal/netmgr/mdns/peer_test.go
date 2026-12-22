package mdns

import (
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

type parsedResp struct {
	hdr         dnsmessage.Header
	questions   []dnsmessage.Question
	answers     []dnsmessage.Resource
	authorities []dnsmessage.Resource
	additionals []dnsmessage.Resource
}

func parseResponse(t *testing.T, pkt []byte) parsedResp {
	t.Helper()
	var msg dnsmessage.Message
	if err := msg.Unpack(pkt); err != nil {
		t.Fatalf("unpack DNS packet: %v", err)
	}
	return parsedResp{
		hdr:         msg.Header,
		questions:   msg.Questions,
		answers:     msg.Answers,
		authorities: msg.Authorities,
		additionals: msg.Additionals,
	}
}

func TestRenameHyphenatedPreNumberedLengthAndMACFallback(t *testing.T) {
	t.Run("preserves hyphenated base name", func(t *testing.T) {
		r := &Responder{Name: "office-pi"}
		if got := r.Rename(); got != "office-pi-2" {
			t.Fatalf("got %q, want office-pi-2", got)
		}
		if got := r.Rename(); got != "office-pi-3" {
			t.Fatalf("got %q, want office-pi-3", got)
		}
		if got := r.Hostname(); got != "office-pi-3.local" {
			t.Fatalf("Hostname = %q", got)
		}
	})

	t.Run("increments pre-numbered name", func(t *testing.T) {
		r := &Responder{Name: "wa-2"}
		if got := r.Rename(); got != "wa-3" {
			t.Fatalf("got %q, want wa-3", got)
		}
	})

	t.Run("enforces 63-byte RFC 1123 label limit", func(t *testing.T) {
		long := strings.Repeat("a", 63)
		r := &Responder{Name: long}
		got := r.Rename()
		if len(got) > maxLabelLen {
			t.Fatalf("len(%q) = %d > %d", got, len(got), maxLabelLen)
		}
		if !strings.HasSuffix(got, "-2") {
			t.Fatalf("got %q, want -2 suffix", got)
		}
	})

	t.Run("MAC fallback after numeric suffixes exhausted", func(t *testing.T) {
		r := &Responder{
			Name: "wa",
			MAC:  net.HardwareAddr{0xaa, 0xbb, 0xcc, 0xdd, 0x12, 0x34},
		}
		var got string
		for i := 2; i <= maxNumericSuffix; i++ {
			got = r.Rename()
		}
		if got != "wa-99" {
			t.Fatalf("at %d got %q, want wa-99", maxNumericSuffix, got)
		}
		if got = r.Rename(); got != "wa-1234" {
			t.Fatalf("MAC fallback = %q, want wa-1234", got)
		}
		if got = r.Rename(); got != "wa-1234-2" {
			t.Fatalf("after MAC fallback = %q, want wa-1234-2", got)
		}
	})

	t.Run("OnRename callback fires outside lock", func(t *testing.T) {
		var calls []string
		var r *Responder
		r = &Responder{
			Name: "wa",
			OnRename: func(oldLabel, newLabel string) {
				// Calling Label() inside callback must not deadlock.
				calls = append(calls, oldLabel+"->"+newLabel+":"+r.Label())
			},
		}
		r.Rename()
		if len(calls) != 1 || calls[0] != "wa->wa-2:wa-2" {
			t.Fatalf("calls = %v", calls)
		}
	})
}

func TestAnswerDNSSDServices(t *testing.T) {
	r := &Responder{Name: "wa-2", Port: 8080}
	ip := net.IPv4(192, 168, 1, 20)

	t.Run("PTR _wat._tcp.local includes SRV TXT A additionals", func(t *testing.T) {
		resp, err := r.Answer(buildQuery(t, ServiceType, dnsmessage.TypePTR, false), ip)
		if err != nil || resp == nil {
			t.Fatalf("Answer: resp=%v err=%v", resp, err)
		}
		if resp.Unicast {
			t.Error("expected multicast response")
		}
		m := parseResponse(t, resp.Packet)
		if len(m.answers) != 1 {
			t.Fatalf("answers = %d, want 1", len(m.answers))
		}
		ptr, ok := m.answers[0].Body.(*dnsmessage.PTRResource)
		if !ok || ptr.PTR.String() != "wa-2._wat._tcp.local." {
			t.Fatalf("PTR answer = %+v", m.answers[0])
		}
		if uint16(m.answers[0].Header.Class)&cacheFlush != 0 {
			t.Error("shared PTR record must not set cache-flush bit")
		}
		var sawSRV, sawTXT, sawA bool
		for _, rr := range m.additionals {
			switch body := rr.Body.(type) {
			case *dnsmessage.SRVResource:
				sawSRV = true
				if body.Port != 8080 || body.Target.String() != "wa-2.local." {
					t.Errorf("SRV = %+v", body)
				}
				if uint16(rr.Header.Class)&cacheFlush == 0 {
					t.Error("SRV missing cache-flush bit")
				}
			case *dnsmessage.TXTResource:
				sawTXT = true
				if len(body.TXT) == 0 || body.TXT[0] != "path=/" {
					t.Errorf("TXT = %+v", body)
				}
			case *dnsmessage.AResource:
				sawA = true
				if !net.IP(body.A[:]).Equal(ip) {
					t.Errorf("A = %v, want %v", net.IP(body.A[:]), ip)
				}
			}
		}
		if !sawSRV || !sawTXT || !sawA {
			t.Fatalf("additionals missing records: srv=%v txt=%v a=%v", sawSRV, sawTXT, sawA)
		}
	})

	t.Run("PTR _http._tcp.local", func(t *testing.T) {
		resp, err := r.Answer(buildQuery(t, HTTPServiceType, dnsmessage.TypePTR, false), ip)
		if err != nil || resp == nil {
			t.Fatalf("Answer: resp=%v err=%v", resp, err)
		}
		m := parseResponse(t, resp.Packet)
		if len(m.answers) != 1 {
			t.Fatalf("answers = %d, want 1", len(m.answers))
		}
		ptr := m.answers[0].Body.(*dnsmessage.PTRResource)
		if ptr.PTR.String() != "wa-2._http._tcp.local." {
			t.Fatalf("PTR = %s", ptr.PTR)
		}
		if len(m.additionals) != 3 {
			t.Fatalf("additionals = %d, want 3 (SRV, TXT, A)", len(m.additionals))
		}
	})

	t.Run("PTR _services._dns-sd._udp.local enumerates both types", func(t *testing.T) {
		resp, err := r.Answer(buildQuery(t, ServiceEnumName, dnsmessage.TypePTR, false), ip)
		if err != nil || resp == nil {
			t.Fatalf("Answer: resp=%v err=%v", resp, err)
		}
		m := parseResponse(t, resp.Packet)
		got := map[string]bool{}
		for _, rr := range m.answers {
			if ptr, ok := rr.Body.(*dnsmessage.PTRResource); ok {
				got[ptr.PTR.String()] = true
			}
		}
		if !got[ServiceType] || !got[HTTPServiceType] {
			t.Fatalf("enum PTRs = %v", got)
		}
	})

	t.Run("instance SRV query answers with SRV and additional A", func(t *testing.T) {
		resp, err := r.Answer(buildQuery(t, "wa-2._wat._tcp.local.", dnsmessage.TypeSRV, false), ip)
		if err != nil || resp == nil {
			t.Fatalf("Answer: resp=%v err=%v", resp, err)
		}
		m := parseResponse(t, resp.Packet)
		if len(m.answers) != 1 || m.answers[0].Header.Type != dnsmessage.TypeSRV {
			t.Fatalf("answers = %+v", m.answers)
		}
		if len(m.additionals) != 1 || m.additionals[0].Header.Type != dnsmessage.TypeA {
			t.Fatalf("additionals = %+v", m.additionals)
		}
	})

	t.Run("instance TXT query", func(t *testing.T) {
		resp, err := r.Answer(buildQuery(t, "wa-2._wat._tcp.local.", dnsmessage.TypeTXT, false), ip)
		if err != nil || resp == nil {
			t.Fatalf("Answer: resp=%v err=%v", resp, err)
		}
		m := parseResponse(t, resp.Packet)
		if len(m.answers) != 1 || m.answers[0].Header.Type != dnsmessage.TypeTXT {
			t.Fatalf("answers = %+v", m.answers)
		}
	})

	t.Run("other instance SRV query ignored", func(t *testing.T) {
		resp, err := r.Answer(buildQuery(t, "other._wat._tcp.local.", dnsmessage.TypeSRV, false), ip)
		if err != nil || resp != nil {
			t.Fatalf("got resp=%v err=%v, want nil", resp, err)
		}
	})
}

func TestConflictDetectionAdditionalAAAAAndGoodbye(t *testing.T) {
	mine := &Responder{Name: "wa"}

	t.Run("conflict in Additional section of PTR response", func(t *testing.T) {
		other := &Responder{Name: "wa"}
		resp, err := other.Answer(buildQuery(t, ServiceType, dnsmessage.TypePTR, false), net.IPv4(192, 168, 1, 77))
		if err != nil || resp == nil {
			t.Fatalf("Answer: %v %v", resp, err)
		}
		ips := mine.ConflictAddresses(resp.Packet)
		if len(ips) != 1 || !ips[0].Equal(net.IPv4(192, 168, 1, 77)) {
			t.Fatalf("ConflictAddresses = %v, want [192.168.1.77]", ips)
		}
	})

	t.Run("AAAA record claiming same hostname is a conflict", func(t *testing.T) {
		b := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true, Authoritative: true})
		_ = b.StartAnswers()
		n, _ := dnsmessage.NewName("wa.local.")
		var ipv6 [16]byte
		copy(ipv6[:], net.ParseIP("fe80::1").To16())
		_ = b.AAAAResource(dnsmessage.ResourceHeader{
			Name: n, Type: dnsmessage.TypeAAAA, Class: dnsmessage.ClassINET | cacheFlush, TTL: 120,
		}, dnsmessage.AAAAResource{AAAA: ipv6})
		pkt, err := b.Finish()
		if err != nil {
			t.Fatal(err)
		}
		ips := mine.ConflictAddresses(pkt)
		if len(ips) != 1 || !ips[0].Equal(net.ParseIP("fe80::1")) {
			t.Fatalf("ConflictAddresses = %v, want [fe80::1]", ips)
		}
	})

	t.Run("goodbye packet TTL=0 is NOT a conflict", func(t *testing.T) {
		b := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true, Authoritative: true})
		_ = b.StartAnswers()
		n, _ := dnsmessage.NewName("wa.local.")
		_ = b.AResource(dnsmessage.ResourceHeader{
			Name: n, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET | cacheFlush, TTL: 0,
		}, dnsmessage.AResource{A: [4]byte{192, 168, 1, 99}})
		pkt, err := b.Finish()
		if err != nil {
			t.Fatal(err)
		}
		if ips := mine.ConflictAddresses(pkt); len(ips) != 0 {
			t.Fatalf("goodbye packet treated as conflict: %v", ips)
		}
	})
}

func TestProbeAndSimultaneousTieBreaking(t *testing.T) {
	a := &Responder{Name: "wa"}
	b := &Responder{Name: "wa"}
	ipLow := net.IPv4(192, 168, 1, 10)
	ipHigh := net.IPv4(192, 168, 1, 20)

	probeLow, err := a.Probe(ipLow)
	if err != nil {
		t.Fatal(err)
	}
	probeHigh, err := b.Probe(ipHigh)
	if err != nil {
		t.Fatal(err)
	}

	// Lower IP loses to higher IP.
	if peer, lose := a.ProbeConflict(probeHigh, ipLow, []Iface{{Index: 1, IP: ipLow}}); !lose || !peer.Equal(ipHigh) {
		t.Fatalf("low vs high: peer=%v lose=%v, want lose to %v", peer, lose, ipHigh)
	}
	// Higher IP wins against lower IP.
	if peer, lose := b.ProbeConflict(probeLow, ipHigh, []Iface{{Index: 1, IP: ipHigh}}); lose {
		t.Fatalf("high vs low: unexpectedly lost to %v", peer)
	}
	// Own looped-back probe is never a conflict.
	if peer, lose := a.ProbeConflict(probeLow, ipLow, []Iface{{Index: 1, IP: ipLow}}); lose {
		t.Fatalf("own probe caused tie-break loss: %v", peer)
	}
}

func TestPeerDiscoveryExpirySelfExclusionAndSorting(t *testing.T) {
	now := time.Unix(1700000000, 0)
	self := &Responder{Name: "wa", Port: 80}
	self.SetOwnIPs([]net.IP{net.IPv4(192, 168, 1, 10)})

	// Observe our own announcement: must NOT appear in Peers.
	selfPkt, err := self.Announce(net.IPv4(192, 168, 1, 10))
	if err != nil {
		t.Fatal(err)
	}
	self.Observe(selfPkt, now)
	if got := self.PeersAt(now); len(got) != 0 {
		t.Fatalf("self appeared as peer: %+v", got)
	}

	// Observe two peers (out of alphabetical order, one with custom port and two IPs).
	p3 := &Responder{Name: "wa-3", Port: 8080}
	pkt3a, _ := p3.Announce(net.IPv4(192, 168, 1, 30))
	pkt3b, _ := p3.Announce(net.IPv4(10, 0, 0, 30))
	p2 := &Responder{Name: "wa-2", Port: 80}
	pkt2, _ := p2.Announce(net.IPv4(192, 168, 1, 20))

	self.Observe(pkt3a, now)
	self.Observe(pkt3b, now)
	self.Observe(pkt2, now)

	peers := self.PeersAt(now.Add(10 * time.Second))
	if len(peers) != 2 {
		t.Fatalf("peers = %+v, want 2", peers)
	}
	// Sorted deterministically by Host: wa-2.local then wa-3.local.
	if peers[0].Name != "wa-2" || peers[0].Host != "wa-2.local" || peers[0].Port != 80 ||
		peers[0].URL != "http://wa-2.local/" || strings.Join(peers[0].IPs, ",") != "192.168.1.20" {
		t.Fatalf("peers[0] = %+v", peers[0])
	}
	if peers[1].Name != "wa-3" || peers[1].Host != "wa-3.local" || peers[1].Port != 8080 ||
		peers[1].URL != "http://wa-3.local:8080/" || strings.Join(peers[1].IPs, ",") != "10.0.0.30,192.168.1.30" {
		t.Fatalf("peers[1] = %+v", peers[1])
	}

	// Refresh wa-2 at t+100s, let wa-3 expire at t+120s.
	self.Observe(pkt2, now.Add(100*time.Second))
	peers = self.PeersAt(now.Add(121 * time.Second))
	if len(peers) != 1 || peers[0].Host != "wa-2.local" {
		t.Fatalf("after TTL expiry peers = %+v, want only wa-2.local", peers)
	}

	// Goodbye packet (TTL=0 PTR) immediately removes wa-2.
	gb := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true, Authoritative: true})
	_ = gb.StartAnswers()
	_ = gb.PTRResource(dnsmessage.ResourceHeader{
		Name: mustName(ServiceType), Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET, TTL: 0,
	}, dnsmessage.PTRResource{PTR: mustName("wa-2." + ServiceType)})
	gbPkt, err := gb.Finish()
	if err != nil {
		t.Fatal(err)
	}
	self.Observe(gbPkt, now.Add(122*time.Second))
	if got := self.PeersAt(now.Add(122 * time.Second)); len(got) != 0 {
		t.Fatalf("after goodbye peers = %+v, want empty", got)
	}
}

func TestPeerRejectsInvalidHostAndSelfOldRecordAfterRename(t *testing.T) {
	now := time.Unix(1700000000, 0)
	self := &Responder{Name: "wa", Port: 80}
	ownIP := net.IPv4(192, 168, 1, 10)
	self.SetOwnIPs([]net.IP{ownIP})

	// Cache our own announcement under "wa", then rename ourselves to "wa-2".
	oldSelfPkt, _ := self.Announce(ownIP)
	self.Observe(oldSelfPkt, now)
	self.Rename() // now "wa-2"

	// Our stale pre-rename record still has only our own IP -> must NOT show as peer.
	if got := self.PeersAt(now); len(got) != 0 {
		t.Fatalf("stale pre-rename self record appeared as peer: %+v", got)
	}

	// Now a real peer announces "wa" with another IP: should appear with only its IP, not ours!
	realWa := &Responder{Name: "wa", Port: 80}
	peerPkt, _ := realWa.Announce(net.IPv4(192, 168, 1, 99))
	self.Observe(peerPkt, now)

	peers := self.PeersAt(now)
	if len(peers) != 1 || peers[0].Host != "wa.local" || strings.Join(peers[0].IPs, ",") != "192.168.1.99" {
		t.Fatalf("peers = %+v, want wa.local with [192.168.1.99] only", peers)
	}

	// Packet with non-.local SRV target must be rejected.
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true, Authoritative: true})
	_ = b.StartAnswers()
	_ = b.SRVResource(dnsmessage.ResourceHeader{
		Name: mustName("evil." + ServiceType), Type: dnsmessage.TypeSRV, Class: dnsmessage.ClassINET, TTL: 120,
	}, dnsmessage.SRVResource{Port: 80, Target: mustName("evil.example.com.")})
	badPkt, _ := b.Finish()
	self.Observe(badPkt, now)
	peers = self.PeersAt(now)
	if len(peers) != 1 {
		t.Fatalf("non-.local target accepted: %+v", peers)
	}
}
