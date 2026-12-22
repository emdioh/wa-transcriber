package web

import (
	"context"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emdioh/wa-transcriber/internal/config"
	"github.com/emdioh/wa-transcriber/internal/logbuf"
	"github.com/emdioh/wa-transcriber/internal/netmgr"
	"github.com/emdioh/wa-transcriber/internal/status"
)

type fakeNet struct {
	interfaces          []netmgr.Interface
	apUnavailableReason string
	hostname            string
	peers               []netmgr.Peer
	nets                []netmgr.Network
	saved               []netmgr.SavedNetwork
	policy              netmgr.APPolicy
	apMode              bool
	scanErr             error
	saveErr             error
	savedCalls          []string
	forgotten           []string
}

func (f *fakeNet) Start(context.Context) error { return nil }
func (f *fakeNet) Status() netmgr.Status {
	return netmgr.Status{
		Interfaces:          f.interfaces,
		APUnavailableReason: f.apUnavailableReason,
		Hostname:            f.hostname,
		Peers:               f.peers,
	}
}
func (f *fakeNet) Scan(context.Context) ([]netmgr.Network, error) {
	return f.nets, f.scanErr
}
func (f *fakeNet) SaveNetwork(ssid, pass string) error {
	if f.saveErr != nil {
		return f.saveErr
	}
	f.savedCalls = append(f.savedCalls, ssid+":"+pass)
	f.saved = append(f.saved, netmgr.SavedNetwork{SSID: ssid, Open: pass == ""})
	return nil
}
func (f *fakeNet) ForgetNetwork(ssid string) error {
	f.forgotten = append(f.forgotten, ssid)
	return nil
}
func (f *fakeNet) SetAPPolicy(p netmgr.APPolicy) error  { f.policy = p; return nil }
func (f *fakeNet) APPolicy() netmgr.APPolicy            { return f.policy }
func (f *fakeNet) SavedNetworks() []netmgr.SavedNetwork { return f.saved }
func (f *fakeNet) InAPMode() bool                       { return f.apMode }
func (f *fakeNet) Erase() error                         { return nil }

func newNetHarness(t *testing.T) (*harness, *fakeNet) {
	t.Helper()
	h := newHarness(t)
	h.srv.Close()
	nm := &fakeNet{policy: netmgr.APAuto}
	s := New(Options{
		Config: h.cfg, Status: h.st, Logs: h.logs, WA: h.wa,
		Getenv:  func(k string) string { return h.env[k] },
		Network: nm, NetworkManaged: true,
		Version: "test",
	})
	h.srv = httptest.NewServer(s.Handler())
	t.Cleanup(h.srv.Close)
	h.c = h.newClient()
	h.setup()
	return h, nm
}

func TestNetworkPageShowsInterfacesAndSaved(t *testing.T) {
	h, nm := newNetHarness(t)
	nm.interfaces = []netmgr.Interface{
		{Name: "eth0", Kind: netmgr.KindEthernet, State: netmgr.StateUp, IPs: []string{"10.0.0.2"}},
		{Name: "wlan0", Kind: netmgr.KindWiFi, State: netmgr.StateUp, SSID: "home"},
	}
	nm.saved = []netmgr.SavedNetwork{{SSID: "home", LastOK: time.Now()}}
	_, _, body := h.get(h.c, "/network")
	for _, want := range []string{"wlan0", "home", "Forget", "Scan for networks"} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
}

func TestNetworkScanStoresResults(t *testing.T) {
	h, nm := newNetHarness(t)
	nm.nets = []netmgr.Network{{SSID: "office", Signal: -50, Secured: true}}
	_, _, body := h.post(h.c, "/network/scan", url.Values{})
	if !strings.Contains(body, "1 networks found") {
		t.Fatalf("scan flash missing: %s", body)
	}
	_, _, body = h.get(h.c, "/network")
	if !strings.Contains(body, "office") || !strings.Contains(body, "-50 dBm") {
		t.Fatalf("scan results not shown: %s", body)
	}
}

func TestNetworkConnectValidates(t *testing.T) {
	h, nm := newNetHarness(t)
	_, _, body := h.post(h.c, "/network/connect", url.Values{"ssid": {""}})
	if !strings.Contains(body, "Choose a network") {
		t.Fatalf("empty ssid accepted: %s", body)
	}
	_, _, body = h.post(h.c, "/network/connect", url.Values{"ssid": {"home"}, "passphrase": {"short"}, "secured": {"1"}})
	if !strings.Contains(body, "at least 8") {
		t.Fatalf("short passphrase accepted: %s", body)
	}
	if len(nm.savedCalls) != 0 {
		t.Fatalf("saved a bad network: %v", nm.savedCalls)
	}
	_, _, body = h.post(h.c, "/network/connect", url.Values{"ssid": {"home"}, "passphrase": {"longenough"}})
	if !strings.Contains(body, "Saved") {
		t.Fatalf("connect failed: %s", body)
	}
	if len(nm.savedCalls) != 1 || nm.savedCalls[0] != "home:longenough" {
		t.Fatalf("savedCalls = %v", nm.savedCalls)
	}
}

func TestNetworkConnectFromAPShowsSwitchPage(t *testing.T) {
	h, nm := newNetHarness(t)
	nm.apMode = true
	_, _, body := h.post(h.c, "/network/connect", url.Values{"ssid": {"home"}, "passphrase": {"longenough"}})
	if !strings.Contains(body, "Switching network") || !strings.Contains(body, "wa.local") {
		t.Fatalf("switch page missing: %s", body)
	}
}

func TestNetworkForgetAndPolicy(t *testing.T) {
	h, nm := newNetHarness(t)
	h.post(h.c, "/network/forget", url.Values{"ssid": {"home"}})
	if len(nm.forgotten) != 1 || nm.forgotten[0] != "home" {
		t.Fatalf("forgotten = %v", nm.forgotten)
	}
	_, _, body := h.post(h.c, "/network/policy", url.Values{"policy": {"always"}})
	if nm.policy != netmgr.APAlways || !strings.Contains(body, "always") {
		t.Fatalf("policy = %v, body: %s", nm.policy, body)
	}
}

// The WiFi card is the config section for the connection: it names the
// adapter, offers the scan and takes an SSID by hand, which is the only way
// to join a hidden network.
func TestNetworkPageHasWiFiSection(t *testing.T) {
	h, nm := newNetHarness(t)
	nm.interfaces = []netmgr.Interface{
		{Name: "eth0", Kind: netmgr.KindEthernet, State: netmgr.StateUp},
		{Name: "wlan0", Kind: netmgr.KindWiFi, State: netmgr.StateDown},
	}
	_, _, body := h.get(h.c, "/network")
	for _, want := range []string{
		"Adapter: <code>wlan0</code>",
		"Scan for networks",
		"Join a hidden network",
		"Network name (SSID)",
		"Setup access point",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
}

// Without an adapter there is nothing to scan and no setup AP to run: say so
// instead of offering a button that can only fail.
func TestNetworkPageWithoutAdapter(t *testing.T) {
	h, nm := newNetHarness(t)
	nm.interfaces = []netmgr.Interface{
		{Name: "eth0", Kind: netmgr.KindEthernet, State: netmgr.StateUp, IPs: []string{"10.0.0.2"}},
	}
	_, _, body := h.get(h.c, "/network")
	if !strings.Contains(body, "No WiFi adapter is connected") {
		t.Errorf("no-adapter hint missing: %s", body)
	}
	if strings.Contains(body, "Scan for networks") {
		t.Errorf("scan offered without an adapter: %s", body)
	}
	if strings.Contains(body, "Setup access point") {
		t.Errorf("setup AP policy offered without an adapter: %s", body)
	}
}

// A hidden SSID never appears in a scan, so the manual form must save it.
func TestNetworkConnectHiddenSSID(t *testing.T) {
	h, nm := newNetHarness(t)
	nm.interfaces = []netmgr.Interface{{Name: "wlan0", Kind: netmgr.KindWiFi, State: netmgr.StateUp}}
	_, _, body := h.post(h.c, "/network/connect", url.Values{
		"ssid": {"  CasaNascosta "}, "passphrase": {"longenough"}, "secured": {"1"},
	})
	if !strings.Contains(body, "Saved") {
		t.Fatalf("hidden network not saved: %s", body)
	}
	if len(nm.savedCalls) != 1 || nm.savedCalls[0] != "CasaNascosta:longenough" {
		t.Fatalf("savedCalls = %v", nm.savedCalls)
	}
}

func TestNetworkPageWithoutManager(t *testing.T) {
	h := newHarness(t)
	h.setup()
	_, _, body := h.get(h.c, "/network")
	if !strings.Contains(body, "managed by the host") {
		t.Fatalf("mode-none message missing: %s", body)
	}
}

func TestNetworkPageShowsAPUnavailableReason(t *testing.T) {
	h, nm := newNetHarness(t)
	nm.interfaces = []netmgr.Interface{
		{Name: "wlan0", Kind: netmgr.KindWiFi, State: netmgr.StateUp},
	}
	nm.apUnavailableReason = "WiFi adapter cannot host an access point: use an RT5370 or MT7612U"
	_, _, body := h.get(h.c, "/network")
	if !strings.Contains(body, nm.apUnavailableReason) {
		t.Fatalf("AP unavailable explanation missing: %s", body)
	}
	if strings.Contains(body, "/network/policy") {
		t.Fatalf("AP policy form shown when AP is unavailable: %s", body)
	}
}

func TestNetworkConnectOpenNetwork(t *testing.T) {
	h, nm := newNetHarness(t)
	nm.interfaces = []netmgr.Interface{
		{Name: "wlan0", Kind: netmgr.KindWiFi, State: netmgr.StateUp},
	}
	// From scan results: secured=0, no passphrase.
	_, _, body := h.post(h.c, "/network/connect", url.Values{
		"ssid": {"cafe-open"}, "secured": {"0"},
	})
	if !strings.Contains(body, "Saved") {
		t.Fatalf("open network from scan rejected: %s", body)
	}
	// From hidden-network form: unchecked secured, empty passphrase.
	_, _, body = h.post(h.c, "/network/connect", url.Values{
		"ssid": {"hidden-open"}, "passphrase": {""},
	})
	if !strings.Contains(body, "Saved") {
		t.Fatalf("hidden open network rejected: %s", body)
	}
	if len(nm.savedCalls) != 2 || nm.savedCalls[0] != "cafe-open:" || nm.savedCalls[1] != "hidden-open:" {
		t.Fatalf("savedCalls = %v", nm.savedCalls)
	}
	// Saved networks table marks them as open.
	_, _, body = h.get(h.c, "/network")
	if !strings.Contains(body, "cafe-open") || !strings.Contains(body, "<td>open</td>") {
		t.Fatalf("saved open network not displayed as open: %s", body)
	}
	// Checked secured=1 with empty passphrase is still rejected.
	_, _, body = h.post(h.c, "/network/connect", url.Values{
		"ssid": {"wpa-net"}, "passphrase": {""}, "secured": {"1"},
	})
	if !strings.Contains(body, "at least 8") {
		t.Fatalf("secured network with empty passphrase accepted: %s", body)
	}
}

// wifiStatusNet delegates everything to a real managed netmgr.Manager while
// reporting a deterministic WiFi interface so tests do not depend on host sysfs.
type wifiStatusNet struct {
	netmgr.Manager
}

func (wifiStatusNet) Status() netmgr.Status {
	return netmgr.Status{
		Interfaces: []netmgr.Interface{
			{Name: "wlan0", Kind: netmgr.KindWiFi, State: netmgr.StateUp},
		},
	}
}

func TestNetworkPolicyPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	startServer := func() (*harness, *config.Store) {
		cfg, err := config.Open(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		nm, err := netmgr.NewManaged(dir, nil, netmgr.WithConfigStore(cfg))
		if err != nil {
			t.Fatal(err)
		}
		h := &harness{
			t:    t,
			cfg:  cfg,
			st:   status.New(time.Now()),
			wa:   &fakeWA{},
			logs: logbuf.New(1<<16, nil),
			env:  map[string]string{},
		}
		s := New(Options{
			Config: cfg, Status: h.st, Logs: h.logs, WA: h.wa,
			Getenv:  func(k string) string { return h.env[k] },
			Network: wifiStatusNet{nm}, NetworkManaged: true,
			Version: "test",
		})
		h.srv = httptest.NewServer(s.Handler())
		t.Cleanup(h.srv.Close)
		h.c = h.newClient()
		return h, cfg
	}

	// First boot: set up password and change AP policy to "never".
	h1, _ := startServer()
	h1.setup()
	_, _, body := h1.post(h1.c, "/network/policy", url.Values{"policy": {"never"}})
	if !strings.Contains(body, "never") {
		t.Fatalf("policy save failed: %s", body)
	}
	h1.srv.Close()

	// Simulated restart: fresh config.Store, fresh netmgr.NewManaged, fresh web.Server.
	h2, _ := startServer()
	_, path, _ := h2.post(h2.c, "/login", url.Values{"password": {"correct horse"}})
	if path != "/" {
		t.Fatalf("login after restart landed on %s", path)
	}
	_, _, body = h2.get(h2.c, "/network")
	if !strings.Contains(body, `<option value="never" selected>`) {
		t.Fatalf("saved AP policy not selected after restart:\n%s", body)
	}
}

func TestHostnameAndPeersShownOnStatusAndNetworkPages(t *testing.T) {
	h, nm := newNetHarness(t)
	nm.hostname = "wa-2.local"
	nm.interfaces = []netmgr.Interface{
		{Name: "eth0", Kind: netmgr.KindEthernet, State: netmgr.StateUp, IPs: []string{"192.168.1.11"}},
	}

	// With no peers, hostname is shown and "Other devices" section is hidden.
	_, _, netBody := h.get(h.c, "/network")
	if !strings.Contains(netBody, "Hostname: <code>wa-2.local</code>") {
		t.Errorf("/network missing active hostname:\n%s", netBody)
	}
	if strings.Contains(netBody, "Other devices on this network") {
		t.Errorf("/network showed peers card when empty:\n%s", netBody)
	}

	_, _, stBody := h.get(h.c, "/")
	if !strings.Contains(stBody, "<dt>Hostname</dt><dd><code>wa-2.local</code></dd>") {
		t.Errorf("/ missing active hostname:\n%s", stBody)
	}
	if strings.Contains(stBody, "Other devices on this network") {
		t.Errorf("/ showed peers card when empty:\n%s", stBody)
	}

	// With discovered peers, both pages list clickable links and IPs.
	nm.peers = []netmgr.Peer{
		{Name: "wa", Host: "wa.local", IPs: []string{"192.168.1.10"}, Port: 80, URL: "http://wa.local/"},
		{Name: "office", Host: "office.local", IPs: []string{"192.168.1.30"}, Port: 8080},
	}

	_, _, netBody = h.get(h.c, "/network")
	for _, want := range []string{
		"Other devices on this network",
		`<a href="http://wa.local/">wa.local</a>`,
		`<code>192.168.1.10</code>`,
		`<a href="http://office.local:8080/">office.local</a>`,
		`<code>192.168.1.30</code>`,
	} {
		if !strings.Contains(netBody, want) {
			t.Errorf("/network missing %q:\n%s", want, netBody)
		}
	}

	_, _, stBody = h.get(h.c, "/")
	for _, want := range []string{
		"Other devices on this network",
		`<a href="http://wa.local/">wa.local</a>`,
		`<code>192.168.1.10</code>`,
		`<a href="http://office.local:8080/">office.local</a>`,
	} {
		if !strings.Contains(stBody, want) {
			t.Errorf("/ missing %q:\n%s", want, stBody)
		}
	}
}

func TestPeerURLSanitizationAndHTMLEscaping(t *testing.T) {
	h, nm := newNetHarness(t)
	nm.peers = []netmgr.Peer{
		{Name: `<script>alert(1)</script>`, Host: "evil.local", URL: "javascript:alert(1)"},
	}
	_, _, body := h.get(h.c, "/network")
	if strings.Contains(body, "<script>alert(1)</script>") {
		t.Fatalf("peer name not HTML-escaped:\n%s", body)
	}
	if strings.Contains(body, "javascript:") {
		t.Fatalf("unsafe peer URL rendered:\n%s", body)
	}
	if !strings.Contains(body, "<code>evil.local</code>") {
		t.Fatalf("fallback host code tag missing:\n%s", body)
	}
}

func TestAPModeUsesActiveHostname(t *testing.T) {
	h, nm := newNetHarness(t)
	nm.apMode = true
	nm.hostname = "wa-2.local"

	_, _, body := h.get(h.c, "/network")
	if !strings.Contains(body, "http://wa-2.local/") {
		t.Fatalf("AP banner did not use active hostname:\n%s", body)
	}
	_, _, body = h.post(h.c, "/network/connect", url.Values{"ssid": {"home"}, "passphrase": {"longenough"}})
	if !strings.Contains(body, "http://wa-2.local/") {
		t.Fatalf("AP switch page did not use active hostname:\n%s", body)
	}
}
