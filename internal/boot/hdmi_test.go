package boot

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFormatURLBanner(t *testing.T) {
	if got := FormatURLBanner(nil); got != "" {
		t.Fatalf("nil URLs: got %q, want empty", got)
	}
	if got := FormatURLBanner([]string{"", "   "}); got != "" {
		t.Fatalf("blank URLs: got %q, want empty", got)
	}

	got := FormatURLBanner([]string{"http://wa.local/", "http://192.168.1.40/"})
	if !strings.HasPrefix(got, "\n") || !strings.HasSuffix(got, "\n") {
		t.Fatalf("banner should start and end with newline: %q", got)
	}
	for _, want := range []string{
		"WA Transcriber Web UI:",
		"  http://wa.local/",
		"  http://192.168.1.40/",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("banner missing %q:\n%s", want, got)
		}
	}
}

func TestHDMIConsoleMissingDeviceNoOps(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "tty1")
	h := NewHDMIConsole(missing)
	n, err := h.Write([]byte("hello hdmi\n"))
	if err != nil {
		t.Fatalf("Write to missing device returned err: %v", err)
	}
	if n != len("hello hdmi\n") {
		t.Fatalf("Write returned n=%d, want %d", n, len("hello hdmi\n"))
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("Write must not create missing tty device; stat err=%v", err)
	}
}

func TestHDMIConsoleDefaultPath(t *testing.T) {
	h := NewHDMIConsole("")
	if h.path != DefaultHDMIDevice {
		t.Fatalf("default path = %q, want %q", h.path, DefaultHDMIDevice)
	}
}

func TestHDMIConsoleFilePathAppends(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tty1")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatalf("create fake tty: %v", err)
	}
	h := NewHDMIConsole(p)
	if _, err := h.Write([]byte("first\n")); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if _, err := h.Write([]byte("second\n")); err != nil {
		t.Fatalf("second write: %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read fake tty: %v", err)
	}
	if string(got) != "first\nsecond\n" {
		t.Fatalf("got %q, want %q", string(got), "first\nsecond\n")
	}
}

func TestHDMIConsoleWriterAndNilSafe(t *testing.T) {
	var nilConsole *HDMIConsole
	if _, err := nilConsole.Write([]byte("ignored")); err != nil {
		t.Fatalf("nil receiver Write: %v", err)
	}
	if _, err := NewHDMIConsoleWriter(nil).Write([]byte("ignored")); err != nil {
		t.Fatalf("nil writer Write: %v", err)
	}

	var buf bytes.Buffer
	h := NewHDMIConsoleWriter(&buf)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			msg := fmt.Sprintf("line-%d\n", id)
			for j := 0; j < 20; j++ {
				if _, err := h.Write([]byte(msg)); err != nil {
					t.Errorf("Write: %v", err)
				}
			}
		}(i)
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 8*20 {
		t.Fatalf("got %d lines, want %d", len(lines), 8*20)
	}
	for _, line := range lines {
		if !strings.HasPrefix(line, "line-") || len(line) != len("line-0") {
			t.Fatalf("corrupted/interleaved line: %q", line)
		}
	}
}

func TestConsoleIsTTY(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name    string
		content string
		tty     string
		want    bool
	}{
		{"bbb tty1 is primary", "ttyS0 tty1\n", "tty1", true},
		{"rpi serial is primary", "tty1 ttyAMA0\n", "tty1", false},
		{"only tty1", "tty1\n", "tty1", true},
		{"empty file", "", "tty1", false},
		{"empty target", "tty1\n", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_"))
			if err := os.WriteFile(p, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := consoleIsTTY(p, tc.tty); got != tc.want {
				t.Fatalf("consoleIsTTY(%q, %q) = %v, want %v", tc.content, tc.tty, got, tc.want)
			}
		})
	}
	if consoleIsTTY(filepath.Join(dir, "missing"), "tty1") {
		t.Fatal("missing file must return false")
	}
}

func TestURLMonitorCheckTransitions(t *testing.T) {
	var cur []string
	var buf bytes.Buffer
	m := &URLMonitor{
		URLs: func() []string { return cur },
		Out:  NewHDMIConsoleWriter(&buf),
	}

	// Before networking is up: silent.
	if m.Check() {
		t.Fatal("expected no banner before network is up")
	}
	if buf.Len() != 0 {
		t.Fatalf("unexpected output before network is up: %q", buf.String())
	}

	// Networking comes up: prints once.
	cur = []string{"http://wa.local/", "http://192.168.1.40/"}
	if !m.Check() {
		t.Fatal("expected banner when network comes up")
	}
	firstLen := buf.Len()
	if !strings.Contains(buf.String(), "http://wa.local/") || !strings.Contains(buf.String(), "http://192.168.1.40/") {
		t.Fatalf("banner missing URLs:\n%s", buf.String())
	}

	// Unchanged polls: no spam.
	for i := 0; i < 5; i++ {
		if m.Check() {
			t.Fatalf("poll %d emitted duplicate banner when unchanged", i)
		}
	}
	if buf.Len() != firstLen {
		t.Fatalf("buffer grew on unchanged polls: %d -> %d", firstLen, buf.Len())
	}

	// mDNS hostname clash avoidance changes wa.local -> wa-2.local: reprints.
	cur = []string{"http://wa-2.local/", "http://192.168.1.40/"}
	if !m.Check() {
		t.Fatal("expected banner when .local hostname changed")
	}
	if !strings.Contains(buf.String(), "http://wa-2.local/") {
		t.Fatalf("updated hostname missing:\n%s", buf.String())
	}

	// IP address changes: reprints.
	cur = []string{"http://wa-2.local/", "http://192.168.1.99/"}
	if !m.Check() {
		t.Fatal("expected banner when IP changed")
	}
	if !strings.Contains(buf.String(), "http://192.168.1.99/") {
		t.Fatalf("updated IP missing:\n%s", buf.String())
	}

	// Network drops then comes back up with same addresses: reprints on recovery.
	cur = nil
	if m.Check() {
		t.Fatal("expected no banner when network drops")
	}
	beforeRecovery := buf.Len()
	cur = []string{"http://wa-2.local/", "http://192.168.1.99/"}
	if !m.Check() {
		t.Fatal("expected banner when network recovers")
	}
	if buf.Len() <= beforeRecovery {
		t.Fatal("expected output on recovery")
	}
}

func TestURLMonitorRunPollsAndStops(t *testing.T) {
	var mu sync.Mutex
	cur := []string{"http://wa.local/", "http://10.0.0.5/"}
	var outMu sync.Mutex
	var buf bytes.Buffer
	writer := NewHDMIConsoleWriter(&syncBuffer{mu: &outMu, buf: &buf})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	m := &URLMonitor{
		URLs: func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), cur...)
		},
		Out:          writer,
		PollInterval: 10 * time.Millisecond,
	}

	done := make(chan struct{})
	go func() {
		m.Run(ctx)
		close(done)
	}()

	waitFor := func(substr string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			outMu.Lock()
			s := buf.String()
			outMu.Unlock()
			if strings.Contains(s, substr) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		outMu.Lock()
		s := buf.String()
		outMu.Unlock()
		t.Fatalf("timed out waiting for %q in output:\n%s", substr, s)
	}

	waitFor("http://10.0.0.5/")

	mu.Lock()
	cur = []string{"http://wa-2.local/", "http://10.0.0.8/"}
	mu.Unlock()

	waitFor("http://wa-2.local/")
	waitFor("http://10.0.0.8/")

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("URLMonitor.Run did not stop after context cancel")
	}
}

type syncBuffer struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}
