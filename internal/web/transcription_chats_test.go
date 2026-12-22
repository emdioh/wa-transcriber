package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/emdioh/wa-transcriber/internal/bot"
	"github.com/emdioh/wa-transcriber/internal/config"
	"github.com/emdioh/wa-transcriber/internal/logbuf"
	"github.com/emdioh/wa-transcriber/internal/status"
)

func newChatHarness(t *testing.T) (*harness, *bot.ChatTracker) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Open(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	chats, err := bot.OpenChatTracker(filepath.Join(dir, "chats.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{
		t:    t,
		cfg:  cfg,
		st:   status.New(time.Now()),
		wa:   &fakeWA{lidToPN: map[types.JID]types.JID{}, names: map[types.JID]string{}},
		logs: logbuf.New(1<<16, nil),
		env:  map[string]string{},
	}
	s := New(Options{
		Config:  cfg,
		Status:  h.st,
		Chats:   chats,
		Logs:    h.logs,
		WA:      h.wa,
		Getenv:  func(k string) string { return h.env[k] },
		Addrs:   func() []status.Addr { return []status.Addr{{Interface: "eth0", IP: "10.0.0.2"}} },
		Version: "test",
	})
	h.srv = httptest.NewServer(s.Handler())
	t.Cleanup(h.srv.Close)
	h.c = h.newClient()
	h.setup()
	return h, chats
}

func TestTranscriptionListsAllOverridesPlus10RecentDefaults(t *testing.T) {
	h, chats := newChatHarness(t)
	now := time.Now().UTC()

	// Create 12 manually overridden chats (> 10 to prove ALL overrides are listed).
	// Half have names only in ChatTracker (simulating offline WA / uncached group).
	_ = h.cfg.Update(func(c *config.Config) {
		c.Transcription.Global = false
		c.Transcription.Chats = map[string]bool{}
		for i := range 12 {
			j := types.NewJID(fmt.Sprintf("3933310000%02d", i), types.DefaultUserServer)
			c.Transcription.Chats[j.String()] = i%2 == 0
			chats.Record(bot.ChatEntry{
				Key:      j.String(),
				Name:     fmt.Sprintf("Override %02d", i),
				LastSeen: now.Add(-time.Duration(i) * time.Minute),
			})
		}
	})

	// Create 15 non-overridden recent chats (only the 10 most recent should appear).
	for i := range 15 {
		j := types.NewJID(fmt.Sprintf("3933320000%02d", i), types.DefaultUserServer)
		chats.Record(bot.ChatEntry{
			Key:      j.String(),
			Name:     fmt.Sprintf("Default %02d", i),
			LastSeen: now.Add(-time.Duration(15-i) * time.Minute), // Default 14 newest, Default 00 oldest
		})
	}

	_, _, body := h.get(h.c, "/transcription")

	// All 12 overridden chats must appear.
	for i := range 12 {
		want := fmt.Sprintf("Override %02d", i)
		if !strings.Contains(body, want) {
			t.Fatalf("missing overridden chat %q", want)
		}
	}
	if strings.Count(body, "Reset to default") != 12 {
		t.Fatalf("Reset to default buttons = %d, want 12", strings.Count(body, "Reset to default"))
	}

	// Only the 10 most recent default chats (Default 05..14) must appear; Default 00..04 must not.
	for i := 5; i < 15; i++ {
		want := fmt.Sprintf("Default %02d", i)
		if !strings.Contains(body, want) {
			t.Fatalf("missing recent default chat %q", want)
		}
	}
	for i := range 5 {
		unwanted := fmt.Sprintf("Default %02d", i)
		if strings.Contains(body, unwanted) {
			t.Fatalf("older default chat %q should not be in top 10", unwanted)
		}
	}
	if strings.Count(body, "default (off)") != 10 {
		t.Fatalf("default (off) rows = %d, want 10", strings.Count(body, "default (off)"))
	}
}

func TestTranscriptionToggleRecentDefaultAndReset(t *testing.T) {
	h, chats := newChatHarness(t)
	pn := types.NewJID("393339999999", types.DefaultUserServer)
	lid := types.NewJID("999", types.HiddenUserServer)
	h.wa.lidToPN[lid] = pn
	chats.Record(bot.ChatEntry{
		Key:      pn.String(),
		AltKeys:  []string{lid.String()},
		Name:     "Marco",
		LastSeen: time.Now().UTC(),
	})

	// Initially Marco is a recent default chat (global off -> button says Turn on).
	_, _, body := h.get(h.c, "/transcription")
	if !strings.Contains(body, "Marco") || !strings.Contains(body, "default (off)") || !strings.Contains(body, "Turn on") {
		t.Fatalf("expected Marco in recent default chats:\n%s", body)
	}

	// Toggle Marco on via POST /transcription/chat.
	code, path, body := h.post(h.c, "/transcription/chat", url.Values{
		"key":    {pn.String(), lid.String(), "injected@s.whatsapp.net"},
		"action": {"on"},
	})
	if code != http.StatusOK || path != "/transcription" {
		t.Fatalf("POST /transcription/chat -> %d %s", code, path)
	}
	cfgChats := h.cfg.Get().Transcription.Chats
	if !cfgChats[pn.String()] || !cfgChats[lid.String()] {
		t.Fatalf("Marco not overridden for both keys: %v", cfgChats)
	}
	if _, injected := cfgChats["injected@s.whatsapp.net"]; injected {
		t.Fatalf("injected key was accepted: %v", cfgChats)
	}
	// Marco should now appear ONLY in the overridden section, NOT duplicated in recent defaults.
	if strings.Count(body, "Marco") != 1 || !strings.Contains(body, "Reset to default") || strings.Contains(body, "default (off)") {
		t.Fatalf("Marco should move cleanly from recent defaults to overrides:\n%s", body)
	}

	// Reset Marco back to default.
	_, _, body = h.post(h.c, "/transcription/chat", url.Values{
		"key":    {pn.String(), lid.String()},
		"action": {"remove"},
	})
	if len(h.cfg.Get().Transcription.Chats) != 0 {
		t.Fatalf("Marco not reset: %v", h.cfg.Get().Transcription.Chats)
	}
	if !strings.Contains(body, "Marco") || !strings.Contains(body, "default (off)") {
		t.Fatalf("Marco did not return to recent defaults:\n%s", body)
	}

	// When global default is ON, recent default chat offers Turn off.
	_ = h.cfg.Update(func(c *config.Config) { c.Transcription.Global = true })
	_, _, body = h.get(h.c, "/transcription")
	if !strings.Contains(body, "default (on)") || !strings.Contains(body, `value="off"`) {
		t.Fatalf("with global on, expected Turn off for recent default chat:\n%s", body)
	}
}

func TestTranscriptionRecentChatsHTMLEscapedAndCSRFProtected(t *testing.T) {
	h, chats := newChatHarness(t)
	j := types.NewJID("393338888888", types.DefaultUserServer)
	chats.Record(bot.ChatEntry{
		Key:      j.String(),
		Name:     `<script>alert("xss")</script>`,
		LastSeen: time.Now().UTC(),
	})

	_, _, body := h.get(h.c, "/transcription")
	if strings.Contains(body, "<script>alert") {
		t.Fatalf("unescaped chat name in HTML:\n%s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;alert(&#34;xss&#34;)&lt;/script&gt;") {
		t.Fatalf("escaped chat name missing:\n%s", body)
	}

	// Foreign Origin POST must be refused (CSRF protection).
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/transcription/chat",
		strings.NewReader("key="+url.QueryEscape(j.String())+"&action=on"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://evil.example")
	resp, err := h.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || len(h.cfg.Get().Transcription.Chats) != 0 {
		t.Fatalf("cross-site chat toggle not refused: status=%d chats=%v", resp.StatusCode, h.cfg.Get().Transcription.Chats)
	}

	// Unauthenticated POST must be refused.
	anon := h.newClient()
	req2, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/transcription/chat",
		strings.NewReader("key="+url.QueryEscape(j.String())+"&action=on"))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.Header.Set("Origin", h.srv.URL)
	resp2, err := anon.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized || len(h.cfg.Get().Transcription.Chats) != 0 {
		t.Fatalf("unauthenticated chat toggle not refused: status=%d chats=%v", resp2.StatusCode, h.cfg.Get().Transcription.Chats)
	}
}
