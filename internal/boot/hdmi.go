package boot

import (
	"context"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// DefaultHDMIDevice is the Linux framebuffer virtual console connected to HDMI.
const DefaultHDMIDevice = "/dev/tty1"

const defaultConsoleActivePath = "/sys/class/tty/console/active"

// HDMIConsole writes status banners and pairing output to the HDMI virtual
// console (default /dev/tty1). Writes are serialized so concurrent callers
// (the network-change monitor and WhatsApp QR refresh) never interleave.
//
// When backed by a device path rather than an injected io.Writer, each Write
// opens the device write-only without O_CREATE or acquiring a controlling
// terminal and closes it afterwards. If the device cannot be opened
// (containers, dev machines, headless boards), writes silently no-op.
type HDMIConsole struct {
	mu      sync.Mutex
	path    string
	w       io.Writer
	openTTY func(string) (io.WriteCloser, error)
}

// NewHDMIConsole returns an HDMIConsole targeting path (DefaultHDMIDevice when
// empty).
func NewHDMIConsole(path string) *HDMIConsole {
	if path == "" {
		path = DefaultHDMIDevice
	}
	return &HDMIConsole{path: path}
}

// NewHDMIConsoleWriter returns an HDMIConsole that writes directly to w (used
// in tests). A nil writer behaves as a safe no-op.
func NewHDMIConsoleWriter(w io.Writer) *HDMIConsole {
	return &HDMIConsole{w: w}
}

// Write implements io.Writer. Writes are serialized and gracefully no-op when
// the configured tty device cannot be opened.
func (h *HDMIConsole) Write(p []byte) (int, error) {
	if h == nil || len(p) == 0 {
		return len(p), nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.w != nil {
		return h.w.Write(p)
	}
	if h.path == "" {
		return len(p), nil
	}
	openFn := h.openTTY
	if openFn == nil {
		openFn = func(path string) (io.WriteCloser, error) {
			return openWriteTTY(path)
		}
	}
	f, err := openFn(h.path)
	if err != nil {
		return len(p), nil
	}
	defer f.Close()
	_, _ = f.Write(p)
	return len(p), nil
}

// ConsoleIsTTY reports whether the kernel's primary /dev/console is currently
// routed to tty (for example "tty1"). Callers can use this to avoid printing
// duplicate output to both stderr (/dev/console) and /dev/tty1 when running as
// PID 1.
func ConsoleIsTTY(tty string) bool {
	return consoleIsTTY(defaultConsoleActivePath, tty)
}

func consoleIsTTY(activePath, tty string) bool {
	if tty == "" {
		return false
	}
	b, err := os.ReadFile(activePath)
	if err != nil {
		return false
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return false
	}
	return fields[len(fields)-1] == tty
}

func cleanURLs(urls []string) []string {
	var out []string
	for _, u := range urls {
		if u = strings.TrimSpace(u); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// FormatURLBanner formats the device's web UI URLs into a compact, readable
// ASCII banner for a framebuffer console. It returns "" when no non-empty URLs
// are provided.
func FormatURLBanner(urls []string) string {
	valid := cleanURLs(urls)
	if len(valid) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n----------------------------------------\n")
	b.WriteString("WA Transcriber Web UI:\n")
	for _, u := range valid {
		b.WriteString("  ")
		b.WriteString(u)
		b.WriteByte('\n')
	}
	b.WriteString("----------------------------------------\n")
	return b.String()
}

// URLMonitor polls the device's current web UI URLs and writes a banner to Out
// whenever networking comes up or any IP address / .local hostname changes.
// Unchanged polls produce no output.
type URLMonitor struct {
	// URLs returns the current reachable web UI URLs. An empty slice means
	// networking is not up yet (or the web UI is disabled).
	URLs func() []string
	// Out receives the formatted banner (typically *HDMIConsole; nil skips writing).
	Out io.Writer
	// PollInterval controls how often URLs is polled (default 2s).
	PollInterval time.Duration
	// Log receives an info record whenever the active URLs change (optional).
	Log *slog.Logger

	mu   sync.Mutex
	last []string
}

// Check evaluates the current URLs once and emits a banner if they became
// available or changed since the previous Check. It reports whether a banner
// was emitted.
func (m *URLMonitor) Check() bool {
	if m == nil || m.URLs == nil {
		return false
	}
	urls := cleanURLs(m.URLs())

	m.mu.Lock()
	if len(urls) == 0 {
		m.last = nil
		m.mu.Unlock()
		return false
	}
	if slices.Equal(urls, m.last) {
		m.mu.Unlock()
		return false
	}
	m.last = urls
	m.mu.Unlock()

	banner := FormatURLBanner(urls)
	if m.Out != nil {
		_, _ = io.WriteString(m.Out, banner)
	}
	if m.Log != nil {
		m.Log.Info("device web UI addresses updated", "urls", urls)
	}
	return true
}

// Run polls until ctx is cancelled, checking immediately on start and then on
// every PollInterval tick.
func (m *URLMonitor) Run(ctx context.Context) {
	if m == nil || m.URLs == nil {
		return
	}
	interval := m.PollInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	m.Check()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.Check()
		}
	}
}
