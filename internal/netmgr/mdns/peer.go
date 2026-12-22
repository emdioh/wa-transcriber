package mdns

import (
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	// ServiceType is the DNS-SD service type advertised and browsed by
	// wa-transcriber instances to discover siblings on the LAN.
	ServiceType = "_wat._tcp.local."
	// HTTPServiceType is the standard HTTP DNS-SD service type.
	HTTPServiceType = "_http._tcp.local."
	// ServiceEnumName is the RFC 6763 section 9 service-type enumeration name.
	ServiceEnumName = "_services._dns-sd._udp.local."

	maxPeerTTL      = time.Hour
	maxCacheEntries = 256
)

// Peer is another wa-transcriber instance discovered on the LAN via DNS-SD.
type Peer struct {
	Name string   // DNS-SD instance name, e.g. "wa-2"
	Host string   // mDNS target hostname without trailing dot, e.g. "wa-2.local"
	IPs  []string // sorted IPv4 addresses
	Port int      // HTTP port (e.g. 80)
	URL  string   // clickable URL, e.g. "http://wa-2.local/"
}

type ptrEntry struct {
	name      string
	expiresAt time.Time
}

type srvEntry struct {
	name      string
	host      string // lowercase without trailing dot, e.g. "wa-2.local"
	port      uint16
	expiresAt time.Time
}

// peerCache tracks _wat._tcp.local. instances observed from mDNS traffic.
// Zero value is ready for use.
type peerCache struct {
	mu    sync.Mutex
	ptrs  map[string]ptrEntry
	srvs  map[string]srvEntry
	addrs map[string]map[string]time.Time // host -> ip string -> expiresAt
}

// observe parses a DNS response packet (both Answer and Additional sections)
// and updates the peer cache. Returns true if any _wat._tcp.local. or .local.
// record was processed.
func (c *peerCache) observe(pkt []byte, now time.Time) bool {
	var p dnsmessage.Parser
	hdr, err := p.Start(pkt)
	if err != nil || !hdr.Response {
		return false
	}
	if _, err := p.AllQuestions(); err != nil {
		return false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	updated := false
	for {
		h, err := p.AnswerHeader()
		if err != nil {
			break
		}
		if c.ingestResource(&p, h, now, true) {
			updated = true
		}
	}
	if err := p.SkipAllAuthorities(); err != nil {
		return updated
	}
	for {
		h, err := p.AdditionalHeader()
		if err != nil {
			break
		}
		if c.ingestResource(&p, h, now, false) {
			updated = true
		}
	}
	return updated
}

func (c *peerCache) ingestResource(p *dnsmessage.Parser, h dnsmessage.ResourceHeader, now time.Time, isAnswer bool) bool {
	skip := p.SkipAdditional
	if isAnswer {
		skip = p.SkipAnswer
	}
	nameStr := h.Name.String()
	switch h.Type {
	case dnsmessage.TypePTR:
		if !equalFold(nameStr, ServiceType) {
			_ = skip()
			return false
		}
		ptr, err := p.PTRResource()
		if err != nil {
			return false
		}
		instName, instKey, ok := parseWatInstance(ptr.PTR.String())
		if !ok {
			return false
		}
		if h.TTL == 0 {
			delete(c.ptrs, instKey)
			delete(c.srvs, instKey)
			return true
		}
		if c.ptrs == nil {
			c.ptrs = make(map[string]ptrEntry)
		}
		if _, exists := c.ptrs[instKey]; !exists && len(c.ptrs) >= maxCacheEntries {
			c.pruneLocked(now)
			if len(c.ptrs) >= maxCacheEntries {
				return false
			}
		}
		c.ptrs[instKey] = ptrEntry{name: instName, expiresAt: expiry(now, h.TTL)}
		return true

	case dnsmessage.TypeSRV:
		instName, instKey, ok := parseWatInstance(nameStr)
		if !ok {
			_ = skip()
			return false
		}
		srv, err := p.SRVResource()
		if err != nil {
			return false
		}
		if h.TTL == 0 {
			delete(c.srvs, instKey)
			return true
		}
		host := strings.ToLower(strings.TrimSuffix(srv.Target.String(), "."))
		if !validLocalHost(host) || srv.Port == 0 {
			return false
		}
		if c.srvs == nil {
			c.srvs = make(map[string]srvEntry)
		}
		if _, exists := c.srvs[instKey]; !exists && len(c.srvs) >= maxCacheEntries {
			c.pruneLocked(now)
			if len(c.srvs) >= maxCacheEntries {
				return false
			}
		}
		c.srvs[instKey] = srvEntry{
			name:      instName,
			host:      host,
			port:      srv.Port,
			expiresAt: expiry(now, h.TTL),
		}
		return true

	case dnsmessage.TypeA:
		host := strings.ToLower(strings.TrimSuffix(nameStr, "."))
		if !validLocalHost(host) {
			_ = skip()
			return false
		}
		a, err := p.AResource()
		if err != nil {
			return false
		}
		ipStr := net.IP(a.A[:]).String()
		if h.TTL == 0 {
			if m := c.addrs[host]; m != nil {
				delete(m, ipStr)
				if len(m) == 0 {
					delete(c.addrs, host)
				}
			}
			return true
		}
		if c.addrs == nil {
			c.addrs = make(map[string]map[string]time.Time)
		}
		if _, exists := c.addrs[host]; !exists && len(c.addrs) >= maxCacheEntries {
			c.pruneLocked(now)
			if len(c.addrs) >= maxCacheEntries {
				return false
			}
		}
		m := c.addrs[host]
		if m == nil {
			m = make(map[string]time.Time)
			c.addrs[host] = m
		}
		if _, exists := m[ipStr]; !exists && len(m) >= 16 {
			return false
		}
		m[ipStr] = expiry(now, h.TTL)
		return true

	default:
		_ = skip()
		return false
	}
}

func (c *peerCache) prune(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked(now)
}

func (c *peerCache) pruneLocked(now time.Time) {
	for k, e := range c.ptrs {
		if !now.Before(e.expiresAt) {
			delete(c.ptrs, k)
		}
	}
	for k, e := range c.srvs {
		if !now.Before(e.expiresAt) {
			delete(c.srvs, k)
		}
	}
	for host, ips := range c.addrs {
		for ip, exp := range ips {
			if !now.Before(exp) {
				delete(ips, ip)
			}
		}
		if len(ips) == 0 {
			delete(c.addrs, host)
		}
	}
}

func (c *peerCache) list(now time.Time, selfLabel, selfHost string, ownIPs []net.IP) []Peer {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.pruneLocked(now)
	if len(c.srvs) == 0 {
		return nil
	}

	ownSet := make(map[string]bool, len(ownIPs))
	for _, ip := range ownIPs {
		if ip4 := ip.To4(); ip4 != nil {
			ownSet[ip4.String()] = true
		}
	}

	var out []Peer
	for _, srv := range c.srvs {
		if selfHost != "" && equalFold(srv.host, selfHost) {
			continue
		}
		rawIPs := c.addrs[srv.host]
		hadAnyIP := len(rawIPs) > 0
		var ips []string
		for ip := range rawIPs {
			if ownSet[ip] {
				continue
			}
			ips = append(ips, ip)
		}
		if hadAnyIP && len(ips) == 0 {
			// Every known IP for this instance is one of our own interface IPs
			// (e.g. a stale announcement from before we renamed).
			continue
		}
		if !hadAnyIP && selfLabel != "" && equalFold(srv.name, selfLabel) {
			continue
		}
		sort.Strings(ips)
		out = append(out, Peer{
			Name: srv.name,
			Host: srv.host,
			IPs:  ips,
			Port: int(srv.port),
			URL:  peerURL(srv.host, int(srv.port)),
		})
	}

	sort.Slice(out, func(i, j int) bool {
		hi, hj := strings.ToLower(out[i].Host), strings.ToLower(out[j].Host)
		if hi != hj {
			return hi < hj
		}
		ni, nj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if ni != nj {
			return ni < nj
		}
		return out[i].Port < out[j].Port
	})
	return out
}

// missingRecords returns DNS names that have an unexpired PTR without an SRV,
// or an unexpired SRV whose target host has no known IPv4 address yet.
func (c *peerCache) missingRecords(now time.Time, selfHost string) (needSRV []string, needA []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked(now)

	for instKey := range c.ptrs {
		if _, ok := c.srvs[instKey]; !ok {
			needSRV = append(needSRV, instKey+".")
		}
	}
	seenHost := map[string]bool{}
	for _, srv := range c.srvs {
		if selfHost != "" && equalFold(srv.host, selfHost) {
			continue
		}
		if len(c.addrs[srv.host]) == 0 && !seenHost[srv.host] {
			seenHost[srv.host] = true
			needA = append(needA, srv.host+".")
		}
	}
	sort.Strings(needSRV)
	sort.Strings(needA)
	return needSRV, needA
}

func expiry(now time.Time, ttl uint32) time.Time {
	d := time.Duration(ttl) * time.Second
	if d > maxPeerTTL {
		d = maxPeerTTL
	}
	return now.Add(d)
}

func peerURL(host string, port int) string {
	if host == "" || port <= 0 {
		return ""
	}
	if port == 80 {
		return "http://" + host + "/"
	}
	return fmt.Sprintf("http://%s:%d/", host, port)
}

// parseWatInstance extracts the instance display label and lowercase canonical
// key (without trailing dot) from a full service instance name such as
// "wa-2._wat._tcp.local.".
func parseWatInstance(full string) (name, key string, ok bool) {
	trimmed := strings.TrimSuffix(full, ".")
	suffix := "." + strings.TrimSuffix(ServiceType, ".")
	if len(trimmed) <= len(suffix) || !equalFold(trimmed[len(trimmed)-len(suffix):], suffix) {
		return "", "", false
	}
	label := trimmed[:len(trimmed)-len(suffix)]
	if label == "" || !validInstanceName(label) {
		return "", "", false
	}
	return label, strings.ToLower(trimmed), true
}

func validInstanceName(s string) bool {
	if len(s) == 0 || len(s) > 63 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

// validLocalHost checks that host is a syntactically valid .local DNS name
// (without trailing dot), such as "wa.local" or "wa-2.local".
func validLocalHost(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	if !strings.HasSuffix(host, ".local") || len(host) <= len(".local") {
		return false
	}
	labels := strings.Split(host, ".")
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
				continue
			}
			return false
		}
	}
	return true
}
