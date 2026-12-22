// Package mdns answers mDNS (multicast DNS) queries for a name such as
// wa.local on every interface, advertises DNS-SD services (_wat._tcp.local and
// _http._tcp.local), and browses for sibling wa-transcriber devices on the LAN.
package mdns

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	// TTL is the record lifetime in seconds.
	TTL = 120
	// cacheFlush is the top bit of the record class in a response.
	cacheFlush = 0x8000
	// unicastResponse is the top bit of the question class: reply by unicast.
	unicastResponse = 0x8000
	// defaultPort is the HTTP port advertised when Responder.Port is zero.
	defaultPort = 80
	// maxNumericSuffix is the highest numeric suffix (e.g. wa-99) tried before
	// falling back to a MAC-derived suffix when Responder.MAC is set.
	maxNumericSuffix = 99
	// maxLabelLen is the RFC 1035 / 1123 single DNS label limit.
	maxLabelLen = 63
)

// Response is a packet to send plus how to send it.
type Response struct {
	Packet  []byte
	Unicast bool // send to the querier only, not to the multicast group
}

// Responder answers for one name (e.g. "wa.local"), advertises DNS-SD services
// for it, and tracks sibling _wat._tcp.local instances discovered on the LAN.
// The zero value (with Name set) is ready for use.
type Responder struct {
	// Name is the label before .local, e.g. "wa" or "wa-2".
	Name string
	// Port is the HTTP port advertised in DNS-SD SRV records (default 80).
	Port uint16
	// MAC is an optional hardware address used as a fallback suffix
	// (e.g. wa-a1b2) if numeric suffixes are exhausted.
	MAC net.HardwareAddr
	// TXT holds optional TXT key=value records (defaults to ["path=/"]).
	TXT []string
	// OnRename, if non-nil, is called after a conflict renames the responder.
	OnRename func(oldLabel, newLabel string)

	mu     sync.Mutex
	base   string
	next   int
	ownIPs []net.IP
	peers  peerCache
}

// Rename switches to the next free suffix (wa -> wa-2 -> wa-3, or wa-<mac> as
// a last resort) after a name conflict and returns the new label.
func (r *Responder) Rename() string {
	r.mu.Lock()
	old := r.Name
	if old == "" {
		old = "wa"
	}
	if r.base == "" {
		base, n := splitNumericSuffix(old)
		r.base = base
		r.next = n
	}
	r.next++
	var suffix string
	switch {
	case r.next <= maxNumericSuffix || len(r.MAC) < 2:
		suffix = strconv.Itoa(r.next)
	case r.next == maxNumericSuffix+1:
		suffix = fmt.Sprintf("%02x%02x", r.MAC[len(r.MAC)-2], r.MAC[len(r.MAC)-1])
	default:
		suffix = fmt.Sprintf("%02x%02x-%d", r.MAC[len(r.MAC)-2], r.MAC[len(r.MAC)-1], r.next-maxNumericSuffix)
	}
	newLabel := formatLabel(r.base, suffix)
	r.Name = newLabel
	cb := r.OnRename
	r.mu.Unlock()

	if cb != nil {
		cb(old, newLabel)
	}
	return newLabel
}

// splitNumericSuffix splits a trailing "-N" (where N >= 2) from label.
// Hyphenated non-numeric names like "office-pi" are kept intact with n=1.
func splitNumericSuffix(label string) (base string, n int) {
	i := strings.LastIndexByte(label, '-')
	if i > 0 && i < len(label)-1 {
		tail := label[i+1:]
		if v, err := strconv.Atoi(tail); err == nil && v >= 2 && strconv.Itoa(v) == tail {
			return label[:i], v
		}
	}
	return label, 1
}

// formatLabel joins base and suffix with "-", truncating base if needed so the
// resulting label stays within RFC 1035's 63-byte limit.
func formatLabel(base, suffix string) string {
	maxBase := maxLabelLen - 1 - len(suffix)
	if maxBase < 1 {
		if len(suffix) > maxLabelLen {
			return suffix[:maxLabelLen]
		}
		return suffix
	}
	if len(base) > maxBase {
		base = strings.TrimRight(base[:maxBase], "-")
		if base == "" {
			base = "wa"
		}
	}
	return base + "-" + suffix
}

// Label returns the current label (safe for concurrent use).
func (r *Responder) Label() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.Name
}

// Hostname returns the active .local hostname, e.g. "wa.local" or "wa-2.local".
func (r *Responder) Hostname() string {
	return r.effectiveLabel() + ".local"
}

func (r *Responder) effectiveLabel() string {
	name := r.Label()
	if name == "" {
		return "wa"
	}
	return name
}

func (r *Responder) snapshot() (label string, port uint16, txt []string) {
	r.mu.Lock()
	label = r.Name
	port = r.Port
	if len(r.TXT) > 0 {
		txt = append([]string(nil), r.TXT...)
	}
	r.mu.Unlock()
	if label == "" {
		label = "wa"
	}
	if port == 0 {
		port = defaultPort
	}
	if len(txt) == 0 {
		txt = []string{"path=/"}
	}
	return label, port, txt
}

// SetOwnIPs records the local interface IPv4 addresses so Peers excludes self.
func (r *Responder) SetOwnIPs(ips []net.IP) {
	cp := make([]net.IP, 0, len(ips))
	for _, ip := range ips {
		if ip4 := ip.To4(); ip4 != nil {
			cp = append(cp, append(net.IP(nil), ip4...))
		}
	}
	r.mu.Lock()
	r.ownIPs = cp
	r.mu.Unlock()
}

// Observe inspects an incoming mDNS packet and updates the peer cache.
func (r *Responder) Observe(pkt []byte, now time.Time) bool {
	return r.peers.observe(pkt, now)
}

// PrunePeers expires stale entries from the peer cache as of now.
func (r *Responder) PrunePeers(now time.Time) {
	r.peers.prune(now)
}

// Peers returns currently live sibling wa-transcriber instances on the LAN,
// sorted deterministically and excluding self.
func (r *Responder) Peers() []Peer {
	return r.PeersAt(time.Now())
}

// PeersAt is Peers evaluated at an explicit timestamp (used by tests).
func (r *Responder) PeersAt(now time.Time) []Peer {
	r.mu.Lock()
	label := r.Name
	if label == "" {
		label = "wa"
	}
	ownIPs := append([]net.IP(nil), r.ownIPs...)
	r.mu.Unlock()
	return r.peers.list(now, label, label+".local", ownIPs)
}

// Answer turns a query packet into a response for ip, or returns nil when the
// packet asks for something else. ifIP is the address on the interface the
// query arrived on.
func (r *Responder) Answer(query []byte, ifIP net.IP) (*Response, error) {
	return r.answer(query, ifIP, false)
}

// AnswerTo is Answer for a query that came from a source port other than 5353.
// Such a querier is a "simple resolver" doing one-shot queries (RFC 6762
// section 5.1), and section 6.7 requires a conventional unicast response:
// the query ID and the question are repeated, the cache-flush bit is not set
// and the TTL is at most ten seconds. Android's resolver sends exactly these
// one-shot queries, so without this its resolve of wa.local fails even when
// the packet arrives.
func (r *Responder) AnswerTo(query []byte, ifIP net.IP, legacy bool) (*Response, error) {
	return r.answer(query, ifIP, legacy)
}

const legacyTTL = 10

func (r *Responder) answer(query []byte, ifIP net.IP, legacy bool) (*Response, error) {
	ip4 := ifIP.To4()
	if ip4 == nil {
		return nil, errors.New("mdns: not an IPv4 address")
	}
	var p dnsmessage.Parser
	hdr, err := p.Start(query)
	if err != nil {
		return nil, err
	}
	if hdr.Response {
		return nil, nil // a response, not a query: nothing to answer
	}

	label, port, txt := r.snapshot()
	hostFQDN := mustName(label + ".local.")
	watInst := mustName(label + "." + ServiceType)
	httpInst := mustName(label + "." + HTTPServiceType)
	watSvc := mustName(ServiceType)
	httpSvc := mustName(HTTPServiceType)
	enumSvc := mustName(ServiceEnumName)

	var (
		questions  []dnsmessage.Question
		unicast    bool
		ansHostA   bool
		ansEnum    bool
		ansWatPTR  bool
		ansHTTPPTR bool
		ansWatSRV  bool
		ansWatTXT  bool
		ansHTTPSRV bool
		ansHTTPTXT bool
		addHostA   bool
		addWatSRV  bool
		addWatTXT  bool
		addHTTPSRV bool
		addHTTPTXT bool
	)

	for {
		q, err := p.Question()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			break
		}
		if err != nil {
			return nil, err
		}
		qname := q.Name.String()
		matched := false

		switch {
		case equalFold(qname, hostFQDN.String()):
			if q.Type == dnsmessage.TypeA || q.Type == dnsmessage.TypeALL {
				ansHostA = true
				matched = true
			}
		case equalFold(qname, ServiceEnumName):
			if q.Type == dnsmessage.TypePTR || q.Type == dnsmessage.TypeALL {
				ansEnum = true
				matched = true
			}
		case equalFold(qname, ServiceType):
			if q.Type == dnsmessage.TypePTR || q.Type == dnsmessage.TypeALL {
				ansWatPTR = true
				addWatSRV = true
				addWatTXT = true
				addHostA = true
				matched = true
			}
		case equalFold(qname, HTTPServiceType):
			if q.Type == dnsmessage.TypePTR || q.Type == dnsmessage.TypeALL {
				ansHTTPPTR = true
				addHTTPSRV = true
				addHTTPTXT = true
				addHostA = true
				matched = true
			}
		case equalFold(qname, watInst.String()):
			switch q.Type {
			case dnsmessage.TypeSRV:
				ansWatSRV = true
				addHostA = true
				matched = true
			case dnsmessage.TypeTXT:
				ansWatTXT = true
				matched = true
			case dnsmessage.TypeALL:
				ansWatSRV = true
				ansWatTXT = true
				addHostA = true
				matched = true
			}
		case equalFold(qname, httpInst.String()):
			switch q.Type {
			case dnsmessage.TypeSRV:
				ansHTTPSRV = true
				addHostA = true
				matched = true
			case dnsmessage.TypeTXT:
				ansHTTPTXT = true
				matched = true
			case dnsmessage.TypeALL:
				ansHTTPSRV = true
				ansHTTPTXT = true
				addHostA = true
				matched = true
			}
		}

		if !matched {
			continue
		}
		if uint16(q.Class)&unicastResponse != 0 {
			unicast = true
		}
		questions = append(questions, dnsmessage.Question{
			Name:  q.Name,
			Type:  q.Type,
			Class: dnsmessage.ClassINET,
		})
	}
	if len(questions) == 0 {
		return nil, nil
	}

	// Never duplicate a record in Additional when it is already in Answers.
	if ansHostA {
		addHostA = false
	}
	if ansWatSRV {
		addWatSRV = false
	}
	if ansWatTXT {
		addWatTXT = false
	}
	if ansHTTPSRV {
		addHTTPSRV = false
	}
	if ansHTTPTXT {
		addHTTPTXT = false
	}

	ttl := uint32(TTL)
	uniqueClass := dnsmessage.ClassINET | cacheFlush
	if legacy {
		ttl = legacyTTL
		uniqueClass = dnsmessage.ClassINET
	}
	sharedClass := dnsmessage.ClassINET

	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{
		ID:            responseID(hdr.ID, legacy),
		Response:      true,
		Authoritative: true,
	})
	b.EnableCompression()
	if legacy {
		if err := b.StartQuestions(); err != nil {
			return nil, err
		}
		for _, q := range questions {
			if err := b.Question(q); err != nil {
				return nil, err
			}
		}
	}
	if err := b.StartAnswers(); err != nil {
		return nil, err
	}

	var a [4]byte
	copy(a[:], ip4)
	addA := func() error {
		return b.AResource(dnsmessage.ResourceHeader{
			Name: hostFQDN, Type: dnsmessage.TypeA, Class: uniqueClass, TTL: ttl,
		}, dnsmessage.AResource{A: a})
	}
	addPTR := func(svc, target dnsmessage.Name) error {
		return b.PTRResource(dnsmessage.ResourceHeader{
			Name: svc, Type: dnsmessage.TypePTR, Class: sharedClass, TTL: ttl,
		}, dnsmessage.PTRResource{PTR: target})
	}
	addSRV := func(inst dnsmessage.Name) error {
		return b.SRVResource(dnsmessage.ResourceHeader{
			Name: inst, Type: dnsmessage.TypeSRV, Class: uniqueClass, TTL: ttl,
		}, dnsmessage.SRVResource{Port: port, Target: hostFQDN})
	}
	addTXT := func(inst dnsmessage.Name) error {
		return b.TXTResource(dnsmessage.ResourceHeader{
			Name: inst, Type: dnsmessage.TypeTXT, Class: uniqueClass, TTL: ttl,
		}, dnsmessage.TXTResource{TXT: txt})
	}

	if ansHostA {
		if err := addA(); err != nil {
			return nil, err
		}
	}
	if ansEnum {
		if err := addPTR(enumSvc, watSvc); err != nil {
			return nil, err
		}
		if err := addPTR(enumSvc, httpSvc); err != nil {
			return nil, err
		}
	}
	if ansWatPTR {
		if err := addPTR(watSvc, watInst); err != nil {
			return nil, err
		}
	}
	if ansHTTPPTR {
		if err := addPTR(httpSvc, httpInst); err != nil {
			return nil, err
		}
	}
	if ansWatSRV {
		if err := addSRV(watInst); err != nil {
			return nil, err
		}
	}
	if ansWatTXT {
		if err := addTXT(watInst); err != nil {
			return nil, err
		}
	}
	if ansHTTPSRV {
		if err := addSRV(httpInst); err != nil {
			return nil, err
		}
	}
	if ansHTTPTXT {
		if err := addTXT(httpInst); err != nil {
			return nil, err
		}
	}

	if addWatSRV || addWatTXT || addHTTPSRV || addHTTPTXT || addHostA {
		if err := b.StartAdditionals(); err != nil {
			return nil, err
		}
		if addWatSRV {
			if err := addSRV(watInst); err != nil {
				return nil, err
			}
		}
		if addWatTXT {
			if err := addTXT(watInst); err != nil {
				return nil, err
			}
		}
		if addHTTPSRV {
			if err := addSRV(httpInst); err != nil {
				return nil, err
			}
		}
		if addHTTPTXT {
			if err := addTXT(httpInst); err != nil {
				return nil, err
			}
		}
		if addHostA {
			if err := addA(); err != nil {
				return nil, err
			}
		}
	}

	pkt, err := b.Finish()
	if err != nil {
		return nil, err
	}
	return &Response{Packet: pkt, Unicast: unicast || legacy}, nil
}

// responseID returns the identifier a response carries: zero for multicast
// responses (RFC 6762 section 18.1) and the query's identifier echoed back for
// a legacy unicast response (section 6.7).
func responseID(queryID uint16, legacy bool) uint16 {
	if legacy {
		return queryID
	}
	return 0
}

// Announce builds an unsolicited response advertising the host A record and
// DNS-SD service records (_wat._tcp.local and _http._tcp.local).
func (r *Responder) Announce(ifIP net.IP) ([]byte, error) {
	ip4 := ifIP.To4()
	if ip4 == nil {
		return nil, errors.New("mdns: not an IPv4 address")
	}
	label, port, txt := r.snapshot()
	hostFQDN := mustName(label + ".local.")
	watInst := mustName(label + "." + ServiceType)
	httpInst := mustName(label + "." + HTTPServiceType)
	watSvc := mustName(ServiceType)
	httpSvc := mustName(HTTPServiceType)

	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true, Authoritative: true})
	b.EnableCompression()
	if err := b.StartAnswers(); err != nil {
		return nil, err
	}
	var a [4]byte
	copy(a[:], ip4)
	if err := b.AResource(dnsmessage.ResourceHeader{
		Name:  hostFQDN,
		Type:  dnsmessage.TypeA,
		Class: dnsmessage.ClassINET | cacheFlush,
		TTL:   TTL,
	}, dnsmessage.AResource{A: a}); err != nil {
		return nil, err
	}
	for _, svc := range []struct {
		service  dnsmessage.Name
		instance dnsmessage.Name
	}{
		{watSvc, watInst},
		{httpSvc, httpInst},
	} {
		if err := b.PTRResource(dnsmessage.ResourceHeader{
			Name:  svc.service,
			Type:  dnsmessage.TypePTR,
			Class: dnsmessage.ClassINET,
			TTL:   TTL,
		}, dnsmessage.PTRResource{PTR: svc.instance}); err != nil {
			return nil, err
		}
		if err := b.SRVResource(dnsmessage.ResourceHeader{
			Name:  svc.instance,
			Type:  dnsmessage.TypeSRV,
			Class: dnsmessage.ClassINET | cacheFlush,
			TTL:   TTL,
		}, dnsmessage.SRVResource{Port: port, Target: hostFQDN}); err != nil {
			return nil, err
		}
		if err := b.TXTResource(dnsmessage.ResourceHeader{
			Name:  svc.instance,
			Type:  dnsmessage.TypeTXT,
			Class: dnsmessage.ClassINET | cacheFlush,
			TTL:   TTL,
		}, dnsmessage.TXTResource{TXT: txt}); err != nil {
			return nil, err
		}
	}
	return b.Finish()
}

// Probe builds an RFC 6762 section 8.1/8.2 probe query for r's current
// hostname with the proposed A record in the Authority section for
// simultaneous-probe tie-breaking.
func (r *Responder) Probe(ifIP net.IP) ([]byte, error) {
	ip4 := ifIP.To4()
	if ip4 == nil {
		return nil, errors.New("mdns: not an IPv4 address")
	}
	hostFQDN := r.fqdn()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{})
	b.EnableCompression()
	if err := b.StartQuestions(); err != nil {
		return nil, err
	}
	if err := b.Question(dnsmessage.Question{
		Name:  hostFQDN,
		Type:  dnsmessage.TypeALL,
		Class: dnsmessage.ClassINET | unicastResponse,
	}); err != nil {
		return nil, err
	}
	if err := b.StartAuthorities(); err != nil {
		return nil, err
	}
	var a [4]byte
	copy(a[:], ip4)
	if err := b.AResource(dnsmessage.ResourceHeader{
		Name:  hostFQDN,
		Type:  dnsmessage.TypeA,
		Class: dnsmessage.ClassINET,
		TTL:   TTL,
	}, dnsmessage.AResource{A: a}); err != nil {
		return nil, err
	}
	return b.Finish()
}

// BrowseQuery builds an mDNS PTR query for sibling wa-transcriber instances
// (_wat._tcp.local.).
func BrowseQuery() ([]byte, error) {
	return buildSimpleQuery(ServiceType, dnsmessage.TypePTR)
}

func buildSimpleQuery(name string, qtype dnsmessage.Type) ([]byte, error) {
	n, err := dnsmessage.NewName(name)
	if err != nil {
		return nil, err
	}
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{})
	b.EnableCompression()
	if err := b.StartQuestions(); err != nil {
		return nil, err
	}
	if err := b.Question(dnsmessage.Question{
		Name:  n,
		Type:  qtype,
		Class: dnsmessage.ClassINET,
	}); err != nil {
		return nil, err
	}
	return b.Finish()
}

// ConflictAddresses returns every non-goodbye (TTL > 0) A or AAAA address in a
// response packet's Answer or Additional sections that claims r's current name.
func (r *Responder) ConflictAddresses(pkt []byte) []net.IP {
	var p dnsmessage.Parser
	hdr, err := p.Start(pkt)
	if err != nil || !hdr.Response {
		return nil
	}
	if _, err := p.AllQuestions(); err != nil {
		return nil
	}
	target := r.fqdn().String()
	var ips []net.IP

	collect := func(h dnsmessage.ResourceHeader, isAnswer bool) {
		skip := p.SkipAdditional
		if isAnswer {
			skip = p.SkipAnswer
		}
		if h.TTL == 0 || !equalFold(h.Name.String(), target) {
			_ = skip()
			return
		}
		switch h.Type {
		case dnsmessage.TypeA:
			if a, err := p.AResource(); err == nil {
				ips = append(ips, append(net.IP(nil), a.A[:]...))
			}
		case dnsmessage.TypeAAAA:
			if aaaa, err := p.AAAAResource(); err == nil {
				ips = append(ips, append(net.IP(nil), aaaa.AAAA[:]...))
			}
		default:
			_ = skip()
		}
	}

	for {
		h, err := p.AnswerHeader()
		if err != nil {
			break
		}
		collect(h, true)
	}
	if err := p.SkipAllAuthorities(); err != nil {
		return ips
	}
	for {
		h, err := p.AdditionalHeader()
		if err != nil {
			break
		}
		collect(h, false)
	}
	return ips
}

// OtherAddress looks at an incoming packet and, when it is a response that
// claims r's name (with TTL > 0), returns the first claimed address. It is how
// a name conflict is detected (another device already answers as wa.local).
func (r *Responder) OtherAddress(pkt []byte) (net.IP, bool) {
	ips := r.ConflictAddresses(pkt)
	if len(ips) == 0 {
		return nil, false
	}
	return ips[0], true
}

// ProbeConflict checks an incoming probe query (RFC 6762 section 8.2) for
// simultaneous-probe tie-breaking on r's current hostname. If another host is
// probing the same name with a lexicographically greater IPv4 address than
// localIP, it returns that peer IP and true (meaning r loses and must rename).
func (r *Responder) ProbeConflict(pkt []byte, localIP net.IP, ownIfaces []Iface) (net.IP, bool) {
	localIP4 := localIP.To4()
	if localIP4 == nil {
		return nil, false
	}
	var p dnsmessage.Parser
	hdr, err := p.Start(pkt)
	if err != nil || hdr.Response {
		return nil, false
	}
	target := r.fqdn().String()
	matchesQuery := false
	for {
		q, err := p.Question()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			break
		}
		if err != nil {
			return nil, false
		}
		if equalFold(q.Name.String(), target) && (q.Type == dnsmessage.TypeALL || q.Type == dnsmessage.TypeA) {
			matchesQuery = true
		}
	}
	if !matchesQuery {
		return nil, false
	}
	if err := p.SkipAllAnswers(); err != nil {
		return nil, false
	}
	for {
		h, err := p.AuthorityHeader()
		if err != nil {
			return nil, false
		}
		if h.Type == dnsmessage.TypeA && equalFold(h.Name.String(), target) {
			a, err := p.AResource()
			if err != nil {
				return nil, false
			}
			peerIP := append(net.IP(nil), a.A[:]...)
			if isOwnAddress(peerIP, ownIfaces) {
				continue
			}
			if bytes.Compare(peerIP.To4(), localIP4) > 0 {
				return peerIP, true
			}
			continue
		}
		if err := p.SkipAuthority(); err != nil {
			return nil, false
		}
	}
}

func (r *Responder) fqdn() dnsmessage.Name {
	return mustName(r.effectiveLabel() + ".local.")
}

func mustName(s string) dnsmessage.Name {
	n, err := dnsmessage.NewName(s)
	if err != nil {
		n, _ = dnsmessage.NewName("wa.local.")
	}
	return n
}

// equalFold compares two DNS names case-insensitively (DNS names are
// case-insensitive).
func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}
