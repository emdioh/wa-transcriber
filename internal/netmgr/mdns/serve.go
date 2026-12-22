package mdns

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

const (
	group          = "224.0.0.251:5353"
	probeCount     = 3                      // RFC 6762 section 8.1: 3 probes
	probeInterval  = 250 * time.Millisecond // RFC 6762 section 8.1: 250 ms apart
	announceGap    = time.Second            // between the two unsolicited responses
	announceCheck  = 2 * time.Second        // how often to look for address changes
	browseInterval = 30 * time.Second       // how often to browse _wat._tcp.local.
)

// Iface is one interface the responder serves.
type Iface struct {
	Index int
	IP    net.IP
	Name  string
}

// packetConn is the subset of *ipv4.PacketConn used by serve, allowing
// deterministic in-memory LAN tests without real multicast sockets.
type packetConn interface {
	JoinGroup(ifi *net.Interface, group net.Addr) error
	ReadFrom(b []byte) (n int, cm *ipv4.ControlMessage, src net.Addr, err error)
	WriteTo(b []byte, cm *ipv4.ControlMessage, dst net.Addr) (n int, err error)
	SetReadDeadline(t time.Time) error
}

type serveConfig struct {
	probeCount     int
	probeInterval  time.Duration
	announceGap    time.Duration
	announceCheck  time.Duration
	browseInterval time.Duration
	now            func() time.Time
}

func defaultServeConfig() serveConfig {
	return serveConfig{
		probeCount:     probeCount,
		probeInterval:  probeInterval,
		announceGap:    announceGap,
		announceCheck:  announceCheck,
		browseInterval: browseInterval,
		now:            time.Now,
	}
}

// Listen runs the responder on every interface returned by ifaces until ctx
// ends. Before claiming its hostname it probes the LAN (RFC 6762 section 8.1)
// and renames on clash. Once claimed, it answers host and DNS-SD queries,
// announces new or changed addresses twice one second apart, and periodically
// browses _wat._tcp.local. to discover sibling wa-transcriber instances.
//
// The socket is bound to the wildcard address and joins the multicast group
// per interface, like avahi does. Binding the group address instead (as
// net.ListenMulticastUDP does) has two problems: it cannot receive the
// unicast queries of RFC 6762 section 6.7 that some resolvers send straight to
// the device, and it joins the group itself, so the explicit per-interface
// join fails with EADDRINUSE.
func Listen(ctx context.Context, r *Responder, ifaces func() []Iface, log *slog.Logger) error {
	if log == nil {
		log = slog.Default()
	}
	gaddr, err := net.ResolveUDPAddr("udp4", group)
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 5353})
	if err != nil {
		return err
	}
	defer conn.Close()
	pc := ipv4.NewPacketConn(conn)
	if err := pc.SetControlMessage(ipv4.FlagInterface|ipv4.FlagDst, true); err != nil {
		return err
	}
	if err := pc.SetMulticastLoopback(true); err != nil {
		log.Warn("mdns: enabling multicast loopback", "err", err)
	}
	go func() {
		<-ctx.Done()
		conn.Close()
	}()
	return serve(ctx, pc, gaddr, r, ifaces, defaultServeConfig(), log)
}

func serve(ctx context.Context, pc packetConn, gaddr *net.UDPAddr, r *Responder, ifaces func() []Iface, cfg serveConfig, log *slog.Logger) error {
	if log == nil {
		log = slog.Default()
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.probeInterval <= 0 {
		cfg.probeInterval = probeInterval
	}
	if cfg.announceGap <= 0 {
		cfg.announceGap = announceGap
	}
	if cfg.announceCheck <= 0 {
		cfg.announceCheck = announceCheck
	}
	if cfg.browseInterval <= 0 {
		cfg.browseInterval = browseInterval
	}

	joined := map[int]bool{}
	updateIfaces := func() []Iface {
		cur := ifaces()
		ips := make([]net.IP, 0, len(cur))
		for _, i := range cur {
			if ip4 := i.IP.To4(); ip4 != nil {
				ips = append(ips, ip4)
			}
			if joined[i.Index] {
				continue
			}
			if err := pc.JoinGroup(&net.Interface{Index: i.Index, Name: i.Name}, gaddr); err != nil {
				log.Warn("mdns: join group", "iface", i.Name, "err", err)
				continue
			}
			joined[i.Index] = true
		}
		r.SetOwnIPs(ips)
		return cur
	}

	tr := &addrTracker{last: map[int]net.IP{}}
	announceIfaces := func(changed []Iface) {
		for _, i := range changed {
			go func(i Iface) {
				if err := announce(ctx, pc, r, i, gaddr, cfg.announceGap); err != nil && ctx.Err() == nil {
					log.Warn("mdns: announce", "iface", i.Name, "err", err)
				}
			}(i)
		}
	}

	sendProbes := func(cur []Iface) {
		for _, i := range cur {
			pkt, err := r.Probe(i.IP)
			if err != nil {
				continue
			}
			if _, err := pc.WriteTo(pkt, &ipv4.ControlMessage{IfIndex: i.Index}, gaddr); err != nil && ctx.Err() == nil {
				log.Warn("mdns: probe", "iface", i.Name, "err", err)
			}
		}
	}

	sendBrowse := func(cur []Iface, now time.Time) {
		if len(cur) == 0 {
			return
		}
		pkt, err := BrowseQuery()
		if err != nil {
			return
		}
		for _, i := range cur {
			if _, err := pc.WriteTo(pkt, &ipv4.ControlMessage{IfIndex: i.Index}, gaddr); err != nil && ctx.Err() == nil {
				log.Warn("mdns: browse", "iface", i.Name, "err", err)
			}
		}
		// Follow up on any partially-resolved peer (e.g. a responder that sent
		// only PTR without Additional SRV/A records).
		needSRV, needA := r.peers.missingRecords(now, r.Hostname())
		for _, name := range needSRV {
			q, err := buildSimpleQuery(name, dnsmessage.TypeSRV)
			if err != nil {
				continue
			}
			for _, i := range cur {
				_, _ = pc.WriteTo(q, &ipv4.ControlMessage{IfIndex: i.Index}, gaddr)
			}
		}
		for _, host := range needA {
			q, err := buildSimpleQuery(host, dnsmessage.TypeA)
			if err != nil {
				continue
			}
			for _, i := range cur {
				_, _ = pc.WriteTo(q, &ipv4.ControlMessage{IfIndex: i.Index}, gaddr)
			}
		}
	}

	now := cfg.now()
	probing := cfg.probeCount > 0
	probesSent := 0
	nextProbe := now
	nextCheck := now.Add(cfg.announceCheck)
	nextBrowse := now

	startProbing := func(t time.Time) {
		tr.Reset()
		if cfg.probeCount <= 0 {
			probing = false
			announceIfaces(tr.Changed(updateIfaces()))
			return
		}
		probing = true
		probesSent = 0
		nextProbe = t
	}

	if !probing {
		cur := updateIfaces()
		announceIfaces(tr.Changed(cur))
		sendBrowse(cur, now)
		nextBrowse = now.Add(cfg.browseInterval)
	} else {
		updateIfaces()
	}

	buf := make([]byte, 9000)
	for {
		if ctx.Err() != nil {
			return nil
		}
		now = cfg.now()
		if probing {
			if !now.Before(nextProbe) {
				cur := updateIfaces()
				switch {
				case len(cur) == 0:
					nextProbe = now.Add(cfg.probeInterval)
				case probesSent < cfg.probeCount:
					sendProbes(cur)
					probesSent++
					nextProbe = now.Add(cfg.probeInterval)
				default:
					// Probing finished with no conflict: claim the name.
					probing = false
					announceIfaces(tr.Changed(cur))
					sendBrowse(cur, now)
					nextBrowse = now.Add(cfg.browseInterval)
					nextCheck = now.Add(cfg.announceCheck)
				}
			}
		} else {
			if !now.Before(nextCheck) {
				cur := updateIfaces()
				if changed := tr.Changed(cur); len(changed) > 0 {
					announceIfaces(changed)
					sendBrowse(changed, now)
				}
				r.PrunePeers(now)
				nextCheck = now.Add(cfg.announceCheck)
			}
			if !now.Before(nextBrowse) {
				cur := updateIfaces()
				sendBrowse(cur, now)
				r.PrunePeers(now)
				nextBrowse = now.Add(cfg.browseInterval)
			}
		}

		waitUntil := nextCheck
		if probing {
			waitUntil = nextProbe
		} else if nextBrowse.Before(waitUntil) {
			waitUntil = nextBrowse
		}
		wait := waitUntil.Sub(now)
		if wait < time.Millisecond {
			wait = time.Millisecond
		}
		if err := pc.SetReadDeadline(time.Now().Add(wait)); err != nil {
			return err
		}

		n, cm, src, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}

		pkt := append([]byte(nil), buf[:n]...)
		now = cfg.now()
		cur := updateIfaces()

		// Always feed incoming responses to the peer browser.
		r.Observe(pkt, now)

		// Detect hostname conflicts from any response carrying a non-goodbye
		// A/AAAA record for our active or candidate name with a foreign IP.
		// Our own announcements come back via multicast loopback and LAN
		// reflectors, so own interface IPs are never treated as a conflict.
		conflict := false
		for _, ip := range r.ConflictAddresses(pkt) {
			if !isOwnAddress(ip, cur) {
				old := r.effectiveLabel()
				name := r.Rename()
				log.Warn("mdns: name conflict, renamed", "old", old+".local", "new", name+".local", "ip", ip)
				startProbing(now)
				conflict = true
				break
			}
		}
		if conflict {
			continue
		}

		localIP := localIPFor(cur, cm, src)
		if localIP == nil {
			continue
		}

		if probing {
			// Simultaneous probe tie-breaking (RFC 6762 section 8.2): do not
			// answer queries yet, and yield if another host probes the same
			// name with a lexicographically higher IPv4 address.
			if peerIP, lose := r.ProbeConflict(pkt, localIP, cur); lose {
				old := r.effectiveLabel()
				name := r.Rename()
				log.Warn("mdns: probe tie-break lost, renamed", "old", old+".local", "new", name+".local", "ip", peerIP)
				startProbing(now)
			}
			continue
		}

		// A source port other than 5353 means a one-shot ("simple")
		// resolver: RFC 6762 section 6.7 wants a conventional unicast
		// response, and Android's resolver is exactly that.
		legacy := isLegacySource(src)
		resp, err := r.AnswerTo(pkt, localIP, legacy)
		if err != nil || resp == nil {
			continue
		}
		// A response to a unicast query goes straight back to the
		// querier (RFC 6762 section 6.7); otherwise only the QU bit asks
		// for unicast.
		dst := gaddr
		var outCM *ipv4.ControlMessage
		if resp.Unicast || !isMulticast(cm, gaddr) {
			if ua, ok := src.(*net.UDPAddr); ok {
				dst = ua
			}
		} else if cm != nil && cm.IfIndex != 0 {
			outCM = &ipv4.ControlMessage{IfIndex: cm.IfIndex}
		}
		if _, err := pc.WriteTo(resp.Packet, outCM, dst); err != nil {
			log.Warn("mdns: write", "err", err)
		}
	}
}

// isOwnAddress reports whether ip is one of the addresses the responder
// serves: a record with it is our own announcement coming back, not a
// conflicting device.
func isOwnAddress(ip net.IP, ifaces []Iface) bool {
	for _, i := range ifaces {
		if i.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// isMulticast reports whether the packet was addressed to the mDNS group (a
// control message is missing the destination only when the kernel did not
// provide it, which happens for some unicast packets).
func isMulticast(cm *ipv4.ControlMessage, gaddr *net.UDPAddr) bool {
	if cm == nil || cm.Dst == nil {
		return false
	}
	return cm.Dst.Equal(gaddr.IP)
}

// sender is the part of an *ipv4.PacketConn needed to emit an announcement.
type sender interface {
	WriteTo(b []byte, cm *ipv4.ControlMessage, dst net.Addr) (n int, err error)
}

// announce sends the two unsolicited responses for one interface out of that
// interface, gap apart, as PLAN.md M5 step 9 requires after an address change.
// If the responder is renamed during the gap, the stale second packet is
// skipped.
func announce(ctx context.Context, s sender, r *Responder, i Iface, gaddr net.Addr, gap time.Duration) error {
	label := r.Label()
	pkt, err := r.Announce(i.IP)
	if err != nil {
		return err
	}
	cm := &ipv4.ControlMessage{IfIndex: i.Index}
	for n := 0; ; n++ {
		if n > 0 && r.Label() != label {
			return nil
		}
		if _, err := s.WriteTo(pkt, cm, gaddr); err != nil {
			return err
		}
		if n == 1 {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(gap):
		}
	}
}

// addrTracker remembers the last announced address per interface, so a new or
// changed address is announced exactly once.
type addrTracker struct {
	last map[int]net.IP
}

// Reset clears the tracked addresses so all active interfaces are announced
// again (e.g. after a hostname conflict renames the responder).
func (t *addrTracker) Reset() {
	clear(t.last)
}

// Changed records ifaces and returns those whose address is new or different
// since the previous call, in the order given. Interfaces that disappeared are
// forgotten, so a later return is announced again.
func (t *addrTracker) Changed(ifaces []Iface) []Iface {
	seen := make(map[int]bool, len(ifaces))
	var out []Iface
	for _, i := range ifaces {
		ip := i.IP.To4()
		if ip == nil {
			continue
		}
		seen[i.Index] = true
		if old, ok := t.last[i.Index]; ok && old.Equal(ip) {
			continue
		}
		t.last[i.Index] = ip
		out = append(out, Iface{Index: i.Index, IP: ip, Name: i.Name})
	}
	for idx := range t.last {
		if !seen[idx] {
			delete(t.last, idx)
		}
	}
	return out
}

// isLegacySource reports whether the query came from a source port other than
// 5353, i.e. from a one-shot resolver that expects a conventional unicast
// response (RFC 6762 section 6.7).
func isLegacySource(src net.Addr) bool {
	if ua, ok := src.(*net.UDPAddr); ok {
		return ua.Port != 5353
	}
	return false
}

// localIPFor picks the address to answer with: the destination address of the
// query when the kernel reports one (that is the address the querier used),
// else the address of the interface the query arrived on, else the only
// address there is. Unicast queries arrive without the multicast control
// message on some systems, and dropping them made the device invisible to
// resolvers that ask it directly.
func localIPFor(ifaces []Iface, cm *ipv4.ControlMessage, src net.Addr) net.IP {
	if cm != nil {
		if cm.Dst != nil {
			for _, i := range ifaces {
				if i.IP.Equal(cm.Dst) {
					return i.IP
				}
			}
		}
		for _, i := range ifaces {
			if cm.IfIndex != 0 && i.Index == cm.IfIndex {
				return i.IP
			}
		}
	}
	if len(ifaces) == 1 {
		return ifaces[0].IP
	}
	// Same link as the querier: the first address that shares the /24 the
	// query came from. Only a fallback for when the kernel reports nothing.
	if ua, ok := src.(*net.UDPAddr); ok && ua.IP.To4() != nil {
		for _, i := range ifaces {
			if i.IP.To4()[0] == ua.IP.To4()[0] &&
				i.IP.To4()[1] == ua.IP.To4()[1] &&
				i.IP.To4()[2] == ua.IP.To4()[2] {
				return i.IP
			}
		}
	}
	return nil
}
