package netmgr

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseWPACliStatus(t *testing.T) {
	state, ssid := parseWPACliStatus(readTestdata(t, "wpa_status.txt"))
	if state != "COMPLETED" || ssid != "home-wifi" {
		t.Fatalf("state=%q ssid=%q", state, ssid)
	}
}

func TestParseScanResults(t *testing.T) {
	nets := parseScanResults(readTestdata(t, "scan_results.txt"))
	if len(nets) != 3 {
		t.Fatalf("nets = %+v", nets)
	}
	if nets[0].SSID != "home-wifi" || nets[0].Signal != -45 || !nets[0].Secured {
		t.Errorf("nets[0] = %+v", nets[0])
	}
	if nets[1].SSID != "office" || nets[1].Signal != -80 || !nets[1].Secured {
		t.Errorf("nets[1] = %+v", nets[1])
	}
	if nets[2].SSID != "cafe-open" || nets[2].Signal != -90 || nets[2].Secured {
		t.Errorf("nets[2] = %+v", nets[2])
	}
}

func TestRenderWPAConf(t *testing.T) {
	s, _ := OpenWifiStore(filepath.Join(t.TempDir(), "wifi.json"))
	_ = s.Save("My WiFi", "secret pass")
	conf := renderWPAConf("/run/wat/wpa", s.List())
	for _, want := range []string{
		"ctrl_interface=/run/wat/wpa\n",
		"update_config=0\n",
		"ssid=4d792057694669", // "My WiFi" hex, no quotes
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("conf missing %q:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "secret pass") {
		t.Fatal("passphrase leaked to wpa.conf")
	}
	if !strings.Contains(conf, "priority=1") {
		t.Fatalf("priority missing:\n%s", conf)
	}
}

func TestRenderWPAConfGoldenOpenAndWPA(t *testing.T) {
	s, err := OpenWifiStore(filepath.Join(t.TempDir(), "wifi.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save("home-wifi", "correct horse battery staple"); err != nil {
		t.Fatal(err)
	}
	if err := s.Save("cafe-open", ""); err != nil {
		t.Fatal(err)
	}
	got := renderWPAConf("/run/wat/wpa", s.List())
	want := "ctrl_interface=/run/wat/wpa\n" +
		"update_config=0\n" +
		"network={\n" +
		"\tssid=636166652d6f70656e\n" +
		"\tkey_mgmt=NONE\n" +
		"\tpriority=2\n" +
		"}\n" +
		"network={\n" +
		"\tssid=686f6d652d77696669\n" +
		"\tpsk=f6d02111aaaf20c1ee53179f99ebaf3a63dadc857cb5aed178e600c73b856620\n" +
		"\tpriority=1\n" +
		"}\n"
	if got != want {
		t.Fatalf("wpa.conf mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestWifiConnectRunsDHCP(t *testing.T) {
	r := newFakeRunner(nil)
	ctrl := newFakeWPACtrl()
	ctrl.replies["STATUS"] = [][]byte{readTestdata(t, "wpa_status.txt")}
	dhcp := newFakeDHCP(true)

	w := NewWifiClient("wlan0", testMAC(), r, newFakeOps(), mustWifiStore(t), testLogger())
	w.Ctrl = ctrl
	w.DHCP = dhcp.fn()
	w.PollInterval = time.Millisecond
	w.ConnectTimeout = time.Second

	if err := w.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if calls := ctrl.snapshot(); len(calls) != 1 || calls[0] != "STATUS" {
		t.Errorf("wpactrl calls = %v, want [STATUS]", calls)
	}
	if calls := dhcp.snapshot(); len(calls) != 1 || calls[0] != "dhcp wlan0 "+testMAC().String() {
		t.Errorf("dhcp calls = %v", calls)
	}
	if calls := r.snapshot(); len(calls) != 0 {
		t.Errorf("unexpected external commands during Connect: %v", calls)
	}

	w.StopDHCP()
	if got := dhcp.stopCount(); got != 1 {
		t.Errorf("StopDHCP count = %d, want 1", got)
	}
}

func TestWifiConnectTimesOut(t *testing.T) {
	r := newFakeRunner(nil)
	ctrl := newFakeWPACtrl()
	ctrl.replies["STATUS"] = [][]byte{[]byte("wpa_state=SCANNING\n")}

	w := NewWifiClient("wlan0", testMAC(), r, newFakeOps(), mustWifiStore(t), testLogger())
	w.Ctrl = ctrl
	w.DHCP = newFakeDHCP(true).fn()
	w.PollInterval = time.Millisecond
	w.ConnectTimeout = time.Millisecond

	if err := w.Connect(context.Background()); err == nil {
		t.Fatal("expected a timeout error")
	}
}

func TestWifiScan(t *testing.T) {
	r := newFakeRunner(nil)
	ctrl := newFakeWPACtrl()
	ctrl.replies["SCAN"] = [][]byte{[]byte("OK\n")}
	ctrl.replies["SCAN_RESULTS"] = [][]byte{readTestdata(t, "scan_results.txt")}

	w := NewWifiClient("wlan0", testMAC(), r, newFakeOps(), mustWifiStore(t), testLogger())
	w.Ctrl = ctrl

	nets, err := w.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(nets) != 3 || nets[0].SSID != "home-wifi" {
		t.Fatalf("nets = %+v", nets)
	}
	calls := strings.Join(ctrl.snapshot(), ",")
	if calls != "SCAN,SCAN_RESULTS" {
		t.Errorf("scan sequence = %q, want SCAN,SCAN_RESULTS", calls)
	}
	if runCalls := r.snapshot(); len(runCalls) != 0 {
		t.Errorf("unexpected external commands during Scan: %v", runCalls)
	}
}

func TestWifiConnectAndScanOverUnixSocket(t *testing.T) {
	statusBody := readTestdata(t, "wpa_status.txt")
	scanBody := readTestdata(t, "scan_results.txt")
	ctrlDir := startFakeWPAServer(t, "wlan0", func(conn *net.UnixConn, peer *net.UnixAddr, cmd string) {
		switch cmd {
		case "STATUS":
			_, _ = conn.WriteToUnix(statusBody, peer)
		case "SCAN":
			_, _ = conn.WriteToUnix([]byte("OK\n"), peer)
		case "SCAN_RESULTS":
			_, _ = conn.WriteToUnix(scanBody, peer)
		default:
			t.Errorf("unexpected wpa command %q", cmd)
		}
	})

	r := newFakeRunner(nil)
	dhcp := newFakeDHCP(true)
	w := NewWifiClient("wlan0", testMAC(), r, newFakeOps(), mustWifiStore(t), testLogger())
	w.CtrlDir = ctrlDir // leave w.Ctrl nil to exercise default SocketWPACtrl
	w.DHCP = dhcp.fn()
	w.PollInterval = time.Millisecond
	w.ConnectTimeout = time.Second

	if err := w.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if got := w.CurrentSSID(context.Background()); got != "home-wifi" {
		t.Fatalf("CurrentSSID = %q, want home-wifi", got)
	}
	nets, err := w.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(nets) != 3 || nets[0].SSID != "home-wifi" {
		t.Fatalf("nets = %+v", nets)
	}
	if runCalls := r.snapshot(); len(runCalls) != 0 {
		t.Fatalf("unexpected external commands: %v", runCalls)
	}
}

func mustWifiStore(t *testing.T) *WifiStore {
	t.Helper()
	s, err := OpenWifiStore(filepath.Join(t.TempDir(), "wifi.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestWifiScanStartsTemporaryWPASupplicantWhenNotRunning(t *testing.T) {
	tmp := t.TempDir()
	confPath := filepath.Join(tmp, "wpa.conf")
	ctrlDir := filepath.Join(tmp, "wpa")
	scanBody := readTestdata(t, "scan_results.txt")

	var mu sync.Mutex
	started := false
	stopped := false
	scanResultsCalls := 0

	r := newFakeRunner(nil)
	r.startHook = func(name string, args []string) (func(), func() error, error) {
		mu.Lock()
		started = true
		mu.Unlock()
		done := make(chan struct{})
		return func() {
				mu.Lock()
				if !stopped {
					stopped = true
					close(done)
				}
				mu.Unlock()
			}, func() error {
				<-done
				return nil
			}, nil
	}

	ctrl := &funcWPACtrl{fn: func(_ context.Context, cmd string) ([]byte, error) {
		mu.Lock()
		isStarted := started
		isStopped := stopped
		mu.Unlock()
		if !isStarted || isStopped {
			return nil, fmt.Errorf("wpactrl: send %q: %w", cmd, syscall.ENOENT)
		}
		switch cmd {
		case "PING":
			return []byte("PONG\n"), nil
		case "SCAN":
			return []byte("FAIL-BUSY\n"), nil
		case "SCAN_RESULTS":
			mu.Lock()
			scanResultsCalls++
			n := scanResultsCalls
			mu.Unlock()
			if n == 1 {
				// Simulate async scan still in flight on the first poll.
				return []byte("bssid / frequency / signal level / flags / ssid\n"), nil
			}
			return scanBody, nil
		default:
			return nil, fmt.Errorf("unexpected cmd %q", cmd)
		}
	}}

	w := NewWifiClient("wlan0", testMAC(), r, newFakeOps(), mustWifiStore(t), testLogger())
	w.Ctrl = ctrl
	w.ConfPath = confPath
	w.CtrlDir = ctrlDir
	w.ScanReadyTimeout = time.Second
	w.ScanWait = time.Second
	w.ScanPollInterval = time.Millisecond

	nets, err := w.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(nets) != 3 || nets[0].SSID != "home-wifi" {
		t.Fatalf("nets = %+v", nets)
	}
	if _, err := os.Stat(confPath); err != nil {
		t.Fatalf("expected wpa.conf to be written: %v", err)
	}
	mu.Lock()
	wasStopped := stopped
	polls := scanResultsCalls
	mu.Unlock()
	if !wasStopped {
		t.Fatal("expected temporary wpa_supplicant to be stopped after Scan")
	}
	if polls < 2 {
		t.Fatalf("expected SCAN_RESULTS to poll past empty initial reply, got %d polls", polls)
	}
	calls := strings.Join(r.snapshot(), "\n")
	if !strings.Contains(calls, "wpa_supplicant -i wlan0 -D nl80211 -c "+confPath) {
		t.Fatalf("expected wpa_supplicant start, got:\n%s", calls)
	}
}

type funcWPACtrl struct {
	fn func(ctx context.Context, cmd string) ([]byte, error)
}

func (f *funcWPACtrl) Command(ctx context.Context, cmd string) ([]byte, error) {
	return f.fn(ctx, cmd)
}

func TestWifiScanSurfacesEarlyWPASupplicantExit(t *testing.T) {
	tmp := t.TempDir()
	r := newFakeRunner(nil)
	r.startHook = func(name string, args []string) (func(), func() error, error) {
		return func() {}, func() error {
			return fmt.Errorf("exit status 255: Line 1: unknown global field 'ctrl_interface=/run/wat/wpa'")
		}, nil
	}
	ctrl := &funcWPACtrl{fn: func(_ context.Context, cmd string) ([]byte, error) {
		return nil, fmt.Errorf("wpactrl: send %q: %w", cmd, syscall.ENOENT)
	}}

	w := NewWifiClient("wlan0", testMAC(), r, newFakeOps(), mustWifiStore(t), testLogger())
	w.Ctrl = ctrl
	w.ConfPath = filepath.Join(tmp, "wpa.conf")
	w.CtrlDir = filepath.Join(tmp, "wpa")
	w.ScanReadyTimeout = 5 * time.Second
	w.ScanPollInterval = 200 * time.Millisecond

	start := time.Now()
	_, err := w.Scan(context.Background())
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "unknown global field") {
		t.Fatalf("Scan err = %v, want wpa_supplicant exit stderr", err)
	}
	if elapsed > time.Second {
		t.Fatalf("Scan waited %v instead of failing immediately on exit", elapsed)
	}
}

func TestTailBufferBoundsOutput(t *testing.T) {
	b := &tailBuffer{max: 8}
	_, _ = b.Write([]byte("abcd"))
	_, _ = b.Write([]byte("efgh"))
	if got := b.String(); got != "abcdefgh" {
		t.Fatalf("got %q, want abcdefgh", got)
	}
	_, _ = b.Write([]byte("ij"))
	if got := b.String(); got != "cdefghij" {
		t.Fatalf("got %q, want cdefghij", got)
	}
	_, _ = b.Write([]byte("0123456789"))
	if got := b.String(); got != "23456789" {
		t.Fatalf("got %q, want 23456789", got)
	}
}
