package main

import (
	"net"
	"sort"
	"strings"

	"github.com/emdioh/wa-transcriber/internal/netmgr"
	"github.com/emdioh/wa-transcriber/internal/status"
)

// mdnsHostnameProvider is an optional interface implemented by network managers
// that track the active mDNS hostname (for example after clash avoidance).
type mdnsHostnameProvider interface {
	MDNSHostname() string
}

// activeMDNSHostname returns the active .local hostname for display, falling
// back to "wa.local" in managed or init mode when the manager does not expose
// MDNSHostname or has not claimed a name yet.
func activeMDNSHostname(nm netmgr.Manager, managed, initMode bool) string {
	if p, ok := nm.(mdnsHostnameProvider); ok {
		if h := normalizeLocalHost(p.MDNSHostname()); h != "" {
			return h
		}
	}
	if managed || initMode {
		return "wa.local"
	}
	return ""
}

func normalizeLocalHost(h string) string {
	h = strings.TrimSpace(h)
	h = strings.TrimSuffix(h, ".")
	if h == "" {
		return ""
	}
	if !strings.HasSuffix(strings.ToLower(h), ".local") {
		h += ".local"
	}
	return h
}

// formatWebURL returns http://host/ for port 80 (or empty) and
// http://host:port/ for non-default ports.
func formatWebURL(host, port string) string {
	if port == "" || port == "80" {
		if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
			return "http://[" + host + "]/"
		}
		return "http://" + host + "/"
	}
	return "http://" + net.JoinHostPort(host, port) + "/"
}

// formatDisplayURLs formats the active .local URL (if any) and interface IP
// URLs in deterministic order. It returns nil when the web UI is disabled
// (port == "") or when no interface has an IP address yet.
func formatDisplayURLs(port, mdnsHost string, addrs []status.Addr) []string {
	if port == "" {
		return nil
	}
	sorted := make([]status.Addr, 0, len(addrs))
	for _, a := range addrs {
		ip := strings.TrimSpace(a.IP)
		if ip == "" {
			continue
		}
		sorted = append(sorted, status.Addr{Interface: a.Interface, IP: ip})
	}
	if len(sorted) == 0 {
		return nil
	}
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Interface != sorted[j].Interface {
			return sorted[i].Interface < sorted[j].Interface
		}
		return sorted[i].IP < sorted[j].IP
	})

	seen := make(map[string]bool, len(sorted))
	urls := make([]string, 0, len(sorted)+1)
	if h := normalizeLocalHost(mdnsHost); h != "" {
		urls = append(urls, formatWebURL(h, port))
	}
	for _, a := range sorted {
		if seen[a.IP] {
			continue
		}
		seen[a.IP] = true
		urls = append(urls, formatWebURL(a.IP, port))
	}
	return urls
}

// makeDisplayURLs builds the shared URL provider used by both the HDMI
// network-change monitor and WhatsApp pairing QR refreshes.
func makeDisplayURLs(listen string, nm netmgr.Manager, managed, initMode bool, addrs func() []status.Addr) func() []string {
	port := listenPort(listen)
	if port == "" || addrs == nil {
		return nil
	}
	return func() []string {
		return formatDisplayURLs(port, activeMDNSHostname(nm, managed, initMode), addrs())
	}
}
