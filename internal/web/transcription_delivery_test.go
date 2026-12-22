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

func newDeliveryHarness(t *testing.T) (*harness, *bot.ChatTracker, *bot.TranscriptStore) {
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
	chats.SetProtected(func() map[string]bool {
		return cfg.Get().Transcription.OverriddenKeys()
	})
	transcripts, err := bot.OpenTranscriptStore(filepath.Join(dir, "transcripts.json"))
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
		Config:      cfg,
		Status:      h.st,
		Chats:       chats,
		Transcripts: transcripts,
		Logs:        h.logs,
		WA:          h.wa,
		Getenv:      func(k string) string { return h.env[k] },
		Addrs:       func() []status.Addr { return []status.Addr{{Interface: "eth0", IP: "10.0.0.2"}} },
		Version:     "test",
	})
	h.srv = httptest.NewServer(s.Handler())
	t.Cleanup(h.srv.Close)
	h.c = h.newClient()
	h.setup()
	return h, chats, transcripts
}

func TestGlobalDeliverySetting(t *testing.T) {
	h, _, _ := newDeliveryHarness(t)

	_, _, body := h.get(h.c, "/transcription")
	if !strings.Contains(body, `name="delivery"`) || !strings.Contains(body, `<option value="chat" selected>Reply in original chat</option>`) {
		t.Fatalf("expected delivery select defaulting to chat:\n%s", body)
	}

	// Reject unknown delivery mode.
	_, _, body = h.post(h.c, "/transcription", url.Values{
		"provider": {"openai"}, "delivery": {"pigeon"},
	})
	if !strings.Contains(body, "Unknown delivery mode") || h.cfg.Get().Transcription.Delivery != "" {
		t.Fatalf("invalid delivery mode was not rejected: cfg=%+v", h.cfg.Get().Transcription)
	}

	// Save self, local, chat.
	for _, mode := range []string{config.DeliverySelf, config.DeliveryLocal, config.DeliveryChat} {
		_, _, body = h.post(h.c, "/transcription", url.Values{
			"provider": {"openai"}, "delivery": {mode},
		})
		if !strings.Contains(body, "Settings saved") {
			t.Fatalf("saving delivery=%q failed:\n%s", mode, body)
		}
		if got := h.cfg.Get().Transcription.Delivery; got != mode {
			t.Fatalf("saved Delivery = %q, want %q", got, mode)
		}
		if !strings.Contains(body, fmt.Sprintf(`<option value="%s" selected>`, mode)) {
			t.Fatalf("delivery %q not selected after save", mode)
		}
	}
}

func TestPerChatDeliveryOverrideAndProtection(t *testing.T) {
	h, chats, _ := newDeliveryHarness(t)
	chats.SetMaxEntries(2)

	pn := types.NewJID("393335555555", types.DefaultUserServer)
	lid := types.NewJID("555", types.HiddenUserServer)
	h.wa.lidToPN[lid] = pn
	chats.Record(bot.ChatEntry{
		Key:      pn.String(),
		AltKeys:  []string{lid.String()},
		Name:     "Secret Group",
		LastSeen: time.Now().UTC().Add(-10 * time.Minute),
	})

	// Set per-chat delivery to self from recent default chats; injected key must be ignored.
	_, _, body := h.post(h.c, "/transcription/chat", url.Values{
		"key":      {pn.String(), lid.String(), "evil@s.whatsapp.net"},
		"action":   {"delivery"},
		"delivery": {"self"},
	})
	if !strings.Contains(body, "Chat setting updated") {
		t.Fatalf("delivery update failed:\n%s", body)
	}
	tr := h.cfg.Get().Transcription
	if tr.ChatDelivery[pn.String()] != config.DeliverySelf || tr.ChatDelivery[lid.String()] != config.DeliverySelf {
		t.Fatalf("ChatDelivery = %v", tr.ChatDelivery)
	}
	if _, injected := tr.ChatDelivery["evil@s.whatsapp.net"]; injected {
		t.Fatalf("injected key accepted into ChatDelivery: %v", tr.ChatDelivery)
	}
	if len(tr.Chats) != 0 {
		t.Fatalf("setting delivery must not create auto-transcription override: %v", tr.Chats)
	}
	// Secret Group must appear ONCE (in overridden chats, NOT duplicated in recent defaults).
	if strings.Count(body, "Secret Group") != 1 || !strings.Contains(body, "Reset to default") {
		t.Fatalf("delivery-only overridden chat not shown in overridden section:\n%s", body)
	}

	// Delivery-only overridden chat must be protected from ChatTracker eviction.
	for i := range 5 {
		other := types.NewJID(fmt.Sprintf("39333666660%d", i), types.DefaultUserServer)
		chats.Record(bot.ChatEntry{
			Key:      other.String(),
			Name:     fmt.Sprintf("Other %d", i),
			LastSeen: time.Now().UTC().Add(time.Duration(i) * time.Minute),
		})
	}
	if !chats.HasKey(pn.String()) {
		t.Fatal("chat with per-chat delivery override was evicted from ChatTracker")
	}

	// Status page Overrides count must include delivery-only overridden chats.
	_, _, statusBody := h.get(h.c, "/")
	if !strings.Contains(statusBody, "<dt>Chat overrides</dt><dd>1</dd>") {
		t.Fatalf("status page missing delivery-only override in count:\n%s", statusBody)
	}

	// Invalid delivery mode rejected.
	_, _, body = h.post(h.c, "/transcription/chat", url.Values{
		"key":      {pn.String(), lid.String()},
		"action":   {"delivery"},
		"delivery": {"fax"},
	})
	if !strings.Contains(body, "Unknown delivery mode") {
		t.Fatalf("invalid per-chat delivery accepted:\n%s", body)
	}

	// Clearing per-chat delivery back to default removes it from ChatDelivery.
	_, _, body = h.post(h.c, "/transcription/chat", url.Values{
		"key":      {pn.String(), lid.String()},
		"action":   {"delivery"},
		"delivery": {""},
	})
	if len(h.cfg.Get().Transcription.ChatDelivery) != 0 {
		t.Fatalf("ChatDelivery not cleared: %v", h.cfg.Get().Transcription.ChatDelivery)
	}

	// Set both auto and delivery, then action="remove" clears BOTH.
	h.post(h.c, "/transcription/chat", url.Values{"key": {pn.String(), lid.String()}, "action": {"on"}})
	h.post(h.c, "/transcription/chat", url.Values{"key": {pn.String(), lid.String()}, "action": {"delivery"}, "delivery": {"local"}})
	h.post(h.c, "/transcription/chat", url.Values{"key": {pn.String(), lid.String()}, "action": {"remove"}})
	tr = h.cfg.Get().Transcription
	if len(tr.Chats) != 0 || len(tr.ChatDelivery) != 0 {
		t.Fatalf("remove did not clear both Chats and ChatDelivery: %+v", tr)
	}
}

func TestRecentTranscriptionsViewEscapingAndClearCSRF(t *testing.T) {
	h, _, transcripts := newDeliveryHarness(t)

	_, _, body := h.get(h.c, "/transcription")
	if !strings.Contains(body, "Recent transcriptions") || !strings.Contains(body, "No transcriptions recorded yet") {
		t.Fatalf("empty recent transcriptions card missing:\n%s", body)
	}

	t1 := time.Now().UTC().Add(-2 * time.Minute)
	t2 := time.Now().UTC().Add(-1 * time.Minute)
	transcripts.Add(bot.TranscriptEntry{
		Timestamp:  t1,
		ChatKey:    "120363000001@g.us",
		ChatName:   `Team <b>One</b>`,
		SenderName: `<script>evil()</script>`,
		Text:       `First note <img src=x onerror=alert(1)>`,
		Delivery:   config.DeliveryLocal,
	})
	transcripts.Add(bot.TranscriptEntry{
		Timestamp:  t2,
		ChatKey:    "393331111111@s.whatsapp.net",
		ChatName:   "Anna",
		SenderName: "Anna",
		Text:       "Second newer note",
		Delivery:   config.DeliverySelf,
		OnDemand:   true,
	})

	_, _, body = h.get(h.c, "/transcription")
	// Newest first: "Second newer note" appears before "First note".
	idxNew := strings.Index(body, "Second newer note")
	idxOld := strings.Index(body, "First note")
	if idxNew < 0 || idxOld < 0 || idxNew > idxOld {
		t.Fatalf("recent transcriptions not ordered newest-first (new=%d old=%d)", idxNew, idxOld)
	}
	// Badges shown.
	if !strings.Contains(body, "Self-chat") || !strings.Contains(body, "Local") || !strings.Contains(body, "!t") {
		t.Fatalf("delivery / on-demand badges missing:\n%s", body)
	}
	// HTML escaping of chat name, sender name, and text.
	for _, raw := range []string{`<script>evil()</script>`, `<img src=x`, `Team <b>One</b>`} {
		if strings.Contains(body, raw) {
			t.Fatalf("unescaped HTML %q in recent transcriptions:\n%s", raw, body)
		}
	}
	for _, escaped := range []string{`&lt;script&gt;evil()&lt;/script&gt;`, `&lt;img src=x onerror=alert(1)&gt;`, `Team &lt;b&gt;One&lt;/b&gt;`} {
		if !strings.Contains(body, escaped) {
			t.Fatalf("expected escaped HTML %q missing:\n%s", escaped, body)
		}
	}

	// Foreign Origin POST to clear must be refused (CSRF 403).
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/transcription/recent/clear", nil)
	req.Header.Set("Origin", "http://evil.example")
	resp, err := h.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || len(transcripts.List(0)) != 2 {
		t.Fatalf("cross-site clear not refused: status=%d count=%d", resp.StatusCode, len(transcripts.List(0)))
	}

	// Unauthenticated POST to clear must be refused (401).
	anon := h.newClient()
	req2, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/transcription/recent/clear", nil)
	req2.Header.Set("Origin", h.srv.URL)
	resp2, err := anon.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized || len(transcripts.List(0)) != 2 {
		t.Fatalf("unauthenticated clear not refused: status=%d count=%d", resp2.StatusCode, len(transcripts.List(0)))
	}

	// Authenticated same-origin Clear succeeds.
	_, _, body = h.post(h.c, "/transcription/recent/clear", url.Values{})
	if !strings.Contains(body, "Recent transcriptions cleared") || len(transcripts.List(0)) != 0 {
		t.Fatalf("clear failed: count=%d", len(transcripts.List(0)))
	}
}
