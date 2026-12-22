package main

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/emdioh/wa-transcriber/internal/boot"
	"github.com/emdioh/wa-transcriber/internal/netmgr"
	"github.com/emdioh/wa-transcriber/internal/status"
)

type stubNetMgr struct{}

func (stubNetMgr) Start(context.Context) error                    { return nil }
func (stubNetMgr) Status() netmgr.Status                          { return netmgr.Status{} }
func (stubNetMgr) Scan(context.Context) ([]netmgr.Network, error) { return nil, nil }
func (stubNetMgr) SaveNetwork(string, string) error               { return nil }
func (stubNetMgr) ForgetNetwork(string) error                     { return nil }
func (stubNetMgr) SetAPPolicy(netmgr.APPolicy) error              { return nil }
func (stubNetMgr) APPolicy() netmgr.APPolicy                      { return netmgr.APAuto }
func (stubNetMgr) SavedNetworks() []netmgr.SavedNetwork           { return nil }
func (stubNetMgr) InAPMode() bool                                 { return false }
func (stubNetMgr) Erase() error                                   { return nil }

type mdnsStubNetMgr struct {
	stubNetMgr
	mu   sync.Mutex
	host string
}

func (m *mdnsStubNetMgr) MDNSHostname() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.host
}

func (m *mdnsStubNetMgr) setHost(h string) {
	m.mu.Lock()
	m.host = h
	m.mu.Unlock()
}

func TestActiveMDNSHostname(t *testing.T) {
	cases := []struct {
		name     string
		nm       netmgr.Manager
		managed  bool
		initMode bool
		want     string
	}{
		{
			name:     "provider returns full .local",
			nm:       &mdnsStubNetMgr{host: "wa-2.local"},
			managed:  true,
			initMode: true,
			want:     "wa-2.local",
		},
		{
			name:     "provider returns bare label",
			nm:       &mdnsStubNetMgr{host: "kitchen"},
			managed:  true,
			initMode: false,
			want:     "kitchen.local",
		},
		{
			name:     "provider returns FQDN with trailing dot",
			nm:       &mdnsStubNetMgr{host: "wa-3.local."},
			managed:  false,
			initMode: false,
			want:     "wa-3.local",
		},
		{
			name:     "provider empty falls back in managed mode",
			nm:       &mdnsStubNetMgr{host: ""},
			managed:  true,
			initMode: false,
			want:     "wa.local",
		},
		{
			name:     "provider empty falls back in init mode",
			nm:       &mdnsStubNetMgr{host: ""},
			managed:  false,
			initMode: true,
			want:     "wa.local",
		},
		{
			name:     "provider empty returns empty in non-managed non-init mode",
			nm:       &mdnsStubNetMgr{host: ""},
			managed:  false,
			initMode: false,
			want:     "",
		},
		{
			name:     "no provider falls back in managed mode",
			nm:       stubNetMgr{},
			managed:  true,
			initMode: false,
			want:     "wa.local",
		},
		{
			name:     "no provider falls back in init mode",
			nm:       stubNetMgr{},
			managed:  false,
			initMode: true,
			want:     "wa.local",
		},
		{
			name:     "no provider returns empty in docker/dev mode",
			nm:       stubNetMgr{},
			managed:  false,
			initMode: false,
			want:     "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := activeMDNSHostname(tc.nm, tc.managed, tc.initMode); got != tc.want {
				t.Fatalf("activeMDNSHostname() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFormatDisplayURLs(t *testing.T) {
	cases := []struct {
		name     string
		port     string
		mdnsHost string
		addrs    []status.Addr
		want     []string
	}{
		{
			name:     "port 80 omits port",
			port:     "80",
			mdnsHost: "wa.local",
			addrs:    []status.Addr{{Interface: "eth0", IP: "192.168.1.40"}},
			want:     []string{"http://wa.local/", "http://192.168.1.40/"},
		},
		{
			name:     "non-80 port included",
			port:     "8080",
			mdnsHost: "wa-2.local",
			addrs: []status.Addr{
				{Interface: "wlan0", IP: "192.168.1.55"},
				{Interface: "eth0", IP: "192.168.1.40"},
			},
			want: []string{
				"http://wa-2.local:8080/",
				"http://192.168.1.40:8080/",
				"http://192.168.1.55:8080/",
			},
		},
		{
			name:     "deduplicates identical IPs and skips empty",
			port:     "80",
			mdnsHost: "",
			addrs: []status.Addr{
				{Interface: "eth0", IP: "10.0.0.2"},
				{Interface: "eth0:1", IP: "10.0.0.2"},
				{Interface: "wlan0", IP: ""},
			},
			want: []string{"http://10.0.0.2/"},
		},
		{
			name:     "no IPs yet returns nil",
			port:     "80",
			mdnsHost: "wa.local",
			addrs:    nil,
			want:     nil,
		},
		{
			name:     "disabled web UI returns nil",
			port:     "",
			mdnsHost: "wa.local",
			addrs:    []status.Addr{{Interface: "eth0", IP: "192.168.1.40"}},
			want:     nil,
		},
		{
			name:     "ipv6 host formatted cleanly",
			port:     "80",
			mdnsHost: "",
			addrs:    []status.Addr{{Interface: "eth0", IP: "fd00::1"}},
			want:     []string{"http://[fd00::1]/"},
		},
		{
			name:     "ipv6 with custom port",
			port:     "8080",
			mdnsHost: "",
			addrs:    []status.Addr{{Interface: "eth0", IP: "fd00::1"}},
			want:     []string{"http://[fd00::1]:8080/"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatDisplayURLs(tc.port, tc.mdnsHost, tc.addrs)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("formatDisplayURLs() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMakeDisplayURLsWithURLMonitor(t *testing.T) {
	if fn := makeDisplayURLs("", stubNetMgr{}, true, true, func() []status.Addr { return nil }); fn != nil {
		t.Fatal("disabled -listen must return nil provider")
	}

	nm := &mdnsStubNetMgr{host: "wa.local"}
	var curAddrs []status.Addr
	provider := makeDisplayURLs(":8080", nm, true, true, func() []status.Addr { return curAddrs })

	var buf bytes.Buffer
	mon := &boot.URLMonitor{
		URLs: provider,
		Out:  boot.NewHDMIConsoleWriter(&buf),
	}

	// No IP yet -> nothing printed.
	if mon.Check() {
		t.Fatal("expected no banner before an IP is assigned")
	}

	// DHCP lease arrives -> prints wa.local:8080 and IP:8080.
	curAddrs = []status.Addr{{Interface: "eth0", IP: "192.168.1.40"}}
	if !mon.Check() {
		t.Fatal("expected banner when IP appeared")
	}
	if !strings.Contains(buf.String(), "http://wa.local:8080/") || !strings.Contains(buf.String(), "http://192.168.1.40:8080/") {
		t.Fatalf("unexpected banner:\n%s", buf.String())
	}

	// mDNS clash avoidance renames host -> monitor reprints updated hostname.
	nm.setHost("wa-2.local")
	if !mon.Check() {
		t.Fatal("expected banner after mDNS hostname change")
	}
	if !strings.Contains(buf.String(), "http://wa-2.local:8080/") {
		t.Fatalf("updated hostname missing from banner:\n%s", buf.String())
	}
}
