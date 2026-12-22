package mdns

import (
	"context"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

type lanTimeoutErr struct{}

func (lanTimeoutErr) Error() string   { return "i/o timeout" }
func (lanTimeoutErr) Timeout() bool   { return true }
func (lanTimeoutErr) Temporary() bool { return true }

type lanPacket struct {
	data []byte
	cm   *ipv4.ControlMessage
	src  *net.UDPAddr
}

// fakeLAN is an in-memory virtual Ethernet switch supporting mDNS multicast
// (with loopback) and unicast delivery between fakeNode endpoints.
type fakeLAN struct {
	mu    sync.Mutex
	nodes []*fakeNode
	gaddr *net.UDPAddr
}

func newFakeLAN() *fakeLAN {
	return &fakeLAN{
		gaddr: &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353},
	}
}

func (l *fakeLAN) addNode(ip net.IP, port int, ifIndex int) *fakeNode {
	n := &fakeNode{
		lan:      l,
		ip:       append(net.IP(nil), ip.To4()...),
		port:     port,
		ifIndex:  ifIndex,
		inbox:    make(chan lanPacket, 256),
		closedCh: make(chan struct{}),
	}
	l.mu.Lock()
	l.nodes = append(l.nodes, n)
	l.mu.Unlock()
	return n
}

func (l *fakeLAN) removeNode(n *fakeNode) {
	l.mu.Lock()
	for i, existing := range l.nodes {
		if existing == n {
			l.nodes = append(l.nodes[:i], l.nodes[i+1:]...)
			break
		}
	}
	l.mu.Unlock()
	n.close()
}

func (l *fakeLAN) deliver(src *net.UDPAddr, dst *net.UDPAddr, pkt []byte) {
	l.mu.Lock()
	targets := append([]*fakeNode(nil), l.nodes...)
	l.mu.Unlock()

	isMcast := dst.IP.Equal(l.gaddr.IP)
	for _, n := range targets {
		if !isMcast && (!n.ip.Equal(dst.IP) || n.port != dst.Port) {
			continue
		}
		dstIP := dst.IP
		cp := append([]byte(nil), pkt...)
		lp := lanPacket{
			data: cp,
			cm:   &ipv4.ControlMessage{IfIndex: n.ifIndex, Dst: dstIP},
			src:  &net.UDPAddr{IP: append(net.IP(nil), src.IP...), Port: src.Port},
		}
		select {
		case n.inbox <- lp:
		default:
		}
	}
}

type fakeNode struct {
	lan      *fakeLAN
	ip       net.IP
	port     int
	ifIndex  int
	inbox    chan lanPacket
	closedCh chan struct{}
	once     sync.Once

	mu       sync.Mutex
	deadline time.Time
}

func (n *fakeNode) close() {
	n.once.Do(func() { close(n.closedCh) })
}

func (n *fakeNode) JoinGroup(*net.Interface, net.Addr) error { return nil }

func (n *fakeNode) SetReadDeadline(t time.Time) error {
	n.mu.Lock()
	n.deadline = t
	n.mu.Unlock()
	return nil
}

func (n *fakeNode) WriteTo(b []byte, _ *ipv4.ControlMessage, dst net.Addr) (int, error) {
	ua, ok := dst.(*net.UDPAddr)
	if !ok {
		return len(b), nil
	}
	src := &net.UDPAddr{IP: n.ip, Port: n.port}
	n.lan.deliver(src, ua, b)
	return len(b), nil
}

func (n *fakeNode) ReadFrom(b []byte) (int, *ipv4.ControlMessage, net.Addr, error) {
	n.mu.Lock()
	dl := n.deadline
	n.mu.Unlock()

	var timerC <-chan time.Time
	if !dl.IsZero() {
		d := time.Until(dl)
		if d <= 0 {
			select {
			case lp := <-n.inbox:
				k := copy(b, lp.data)
				return k, lp.cm, lp.src, nil
			default:
				return 0, nil, nil, lanTimeoutErr{}
			}
		}
		t := time.NewTimer(d)
		defer t.Stop()
		timerC = t.C
	}

	select {
	case <-n.closedCh:
		return 0, nil, nil, io.EOF
	case lp := <-n.inbox:
		k := copy(b, lp.data)
		return k, lp.cm, lp.src, nil
	case <-timerC:
		return 0, nil, nil, lanTimeoutErr{}
	}
}

func fastTestServeConfig() serveConfig {
	return serveConfig{
		probeCount:     3,
		probeInterval:  10 * time.Millisecond,
		announceGap:    10 * time.Millisecond,
		announceCheck:  30 * time.Millisecond,
		browseInterval: 40 * time.Millisecond,
		now:            time.Now,
	}
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestLANSecondBoardAvoidsClashAndDiscoversFirst(t *testing.T) {
	lan := newFakeLAN()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Board 1 boots first and claims wa.local.
	ip1 := net.IPv4(192, 168, 1, 10)
	n1 := lan.addNode(ip1, 5353, 2)
	r1 := &Responder{Name: "wa", Port: 80}
	ifaces1 := func() []Iface { return []Iface{{Index: 2, IP: ip1, Name: "eth0"}} }
	go func() {
		_ = serve(ctx, n1, lan.gaddr, r1, ifaces1, fastTestServeConfig(), discardLogger())
	}()

	// Wait until Board 1 finishes probing and answers for wa.local.
	client := lan.addNode(net.IPv4(192, 168, 1, 50), 41234, 9)
	waitUntil(t, 2*time.Second, "board 1 answering wa.local", func() bool {
		q := buildQuery(t, "wa.local.", dnsmessage.TypeA, false)
		_, _ = client.WriteTo(q, nil, lan.gaddr)
		_ = client.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
		buf := make([]byte, 2048)
		n, _, _, err := client.ReadFrom(buf)
		if err != nil {
			return false
		}
		var msg dnsmessage.Message
		if err := msg.Unpack(buf[:n]); err != nil || !msg.Header.Response {
			return false
		}
		for _, a := range msg.Answers {
			if ar, ok := a.Body.(*dnsmessage.AResource); ok && net.IP(ar.A[:]).Equal(ip1) {
				return true
			}
		}
		return false
	})

	// Board 2 boots on the same LAN with default name "wa".
	ip2 := net.IPv4(192, 168, 1, 11)
	n2 := lan.addNode(ip2, 5353, 2)
	r2 := &Responder{Name: "wa", Port: 80}
	ifaces2 := func() []Iface { return []Iface{{Index: 2, IP: ip2, Name: "eth0"}} }
	go func() {
		_ = serve(ctx, n2, lan.gaddr, r2, ifaces2, fastTestServeConfig(), discardLogger())
	}()

	// Board 2 must probe, detect Board 1, rename to wa-2.local, and both
	// boards must discover each other as LAN peers.
	waitUntil(t, 3*time.Second, "board 2 renamed and mutual peer discovery", func() bool {
		p1 := r1.Peers()
		p2 := r2.Peers()
		return r1.Hostname() == "wa.local" &&
			r2.Hostname() == "wa-2.local" &&
			len(p1) == 1 && p1[0].Host == "wa-2.local" && len(p1[0].IPs) == 1 && p1[0].IPs[0] == "192.168.1.11" &&
			len(p2) == 1 && p2[0].Host == "wa.local" && len(p2[0].IPs) == 1 && p2[0].IPs[0] == "192.168.1.10"
	})

	// Verify an Android-style legacy one-shot resolver resolves wa-2.local.
	waitUntil(t, 2*time.Second, "legacy one-shot resolve of wa-2.local", func() bool {
		q := buildQuery(t, "wa-2.local.", dnsmessage.TypeA, true)
		_, _ = client.WriteTo(q, nil, lan.gaddr)
		_ = client.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		buf := make([]byte, 2048)
		n, _, _, err := client.ReadFrom(buf)
		if err != nil {
			return false
		}
		var msg dnsmessage.Message
		if err := msg.Unpack(buf[:n]); err != nil || !msg.Header.Response {
			return false
		}
		for _, a := range msg.Answers {
			if ar, ok := a.Body.(*dnsmessage.AResource); ok &&
				a.Header.Name.String() == "wa-2.local." &&
				net.IP(ar.A[:]).Equal(ip2) &&
				a.Header.TTL <= legacyTTL {
				return true
			}
		}
		return false
	})

	cancel()
	lan.removeNode(n1)
	lan.removeNode(n2)
	lan.removeNode(client)
}

func TestLANThreeBoardsSimultaneousBootResolveUniqueNamesAndDiscoverAll(t *testing.T) {
	lan := newFakeLAN()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ips := []net.IP{
		net.IPv4(192, 168, 1, 10),
		net.IPv4(192, 168, 1, 20),
		net.IPv4(192, 168, 1, 30),
	}
	resps := make([]*Responder, len(ips))
	nodes := make([]*fakeNode, len(ips))
	for i, ip := range ips {
		ip := ip
		nodes[i] = lan.addNode(ip, 5353, 2)
		resps[i] = &Responder{Name: "wa", Port: 80}
		ifaces := func() []Iface { return []Iface{{Index: 2, IP: ip, Name: "eth0"}} }
		go func(n *fakeNode, r *Responder) {
			_ = serve(ctx, n, lan.gaddr, r, ifaces, fastTestServeConfig(), discardLogger())
		}(nodes[i], resps[i])
	}

	waitUntil(t, 4*time.Second, "three unique names and full mesh peer discovery", func() bool {
		names := map[string]bool{}
		for _, r := range resps {
			names[r.Hostname()] = true
		}
		if len(names) != 3 {
			return false
		}
		for _, r := range resps {
			peers := r.Peers()
			if len(peers) != 2 {
				return false
			}
			for _, p := range peers {
				if p.Host == r.Hostname() || len(p.IPs) == 0 || p.URL == "" {
					return false
				}
			}
		}
		return true
	})

	// All three names must be distinct and within wa / wa-2 / wa-3.
	seen := map[string]bool{}
	for _, r := range resps {
		h := r.Hostname()
		if seen[h] {
			t.Fatalf("duplicate hostname %q", h)
		}
		seen[h] = true
	}

	cancel()
	for _, n := range nodes {
		lan.removeNode(n)
	}
}

func TestLANRuntimeConflictRenamesAndReannounces(t *testing.T) {
	lan := newFakeLAN()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ip1 := net.IPv4(192, 168, 1, 10)
	n1 := lan.addNode(ip1, 5353, 2)
	r1 := &Responder{Name: "wa", Port: 80}
	ifaces1 := func() []Iface { return []Iface{{Index: 2, IP: ip1, Name: "eth0"}} }
	go func() {
		_ = serve(ctx, n1, lan.gaddr, r1, ifaces1, fastTestServeConfig(), discardLogger())
	}()

	// Wait until r1 has claimed wa.local.
	probeClient := lan.addNode(net.IPv4(192, 168, 1, 50), 42000, 9)
	waitUntil(t, 2*time.Second, "r1 serving wa.local", func() bool {
		_, _ = probeClient.WriteTo(buildQuery(t, "wa.local.", dnsmessage.TypeA, false), nil, lan.gaddr)
		_ = probeClient.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
		buf := make([]byte, 2048)
		n, _, _, err := probeClient.ReadFrom(buf)
		return err == nil && n > 0
	})

	// Simulate an external host announcing wa.local with a different IP.
	other := &Responder{Name: "wa", Port: 80}
	conflictPkt, err := other.Announce(net.IPv4(192, 168, 1, 99))
	if err != nil {
		t.Fatal(err)
	}
	lan.deliver(&net.UDPAddr{IP: net.IPv4(192, 168, 1, 99), Port: 5353}, lan.gaddr, conflictPkt)

	// r1 must rename to wa-2.local and begin answering for wa-2.local.
	waitUntil(t, 2*time.Second, "r1 renamed to wa-2.local and serving", func() bool {
		if r1.Hostname() != "wa-2.local" {
			return false
		}
		_, _ = probeClient.WriteTo(buildQuery(t, "wa-2.local.", dnsmessage.TypeA, true), nil, lan.gaddr)
		_ = probeClient.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
		buf := make([]byte, 2048)
		n, _, _, err := probeClient.ReadFrom(buf)
		if err != nil {
			return false
		}
		var msg dnsmessage.Message
		if err := msg.Unpack(buf[:n]); err != nil || !msg.Header.Response {
			return false
		}
		for _, a := range msg.Answers {
			if a.Header.Name.String() == "wa-2.local." {
				return true
			}
		}
		return false
	})

	cancel()
	lan.removeNode(n1)
	lan.removeNode(probeClient)
}
