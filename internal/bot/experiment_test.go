package bot

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	"github.com/emdioh/wa-transcriber/internal/config"
)

type probeCall struct {
	chat    types.JID
	quote   Quote
	variant ProbeVariant
}

type fakeProber struct {
	mu      sync.Mutex
	calls   []probeCall
	failFor map[ProbeVariant]error
}

func (f *fakeProber) SendProbe(_ context.Context, chat types.JID, q Quote, variant ProbeVariant) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, probeCall{chat: chat, quote: q, variant: variant})
	if err := f.failFor[variant]; err != nil {
		return "", err
	}
	return "SENT-" + string(variant), nil
}

func (f *fakeProber) snapshot() []probeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]probeCall, len(f.calls))
	copy(out, f.calls)
	return out
}

type capturedRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

type logCapture struct {
	mu      sync.Mutex
	records []capturedRecord
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	attrs := map[string]any{}
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	c.mu.Lock()
	c.records = append(c.records, capturedRecord{level: r.Level, msg: r.Message, attrs: attrs})
	c.mu.Unlock()
	return nil
}

func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *logCapture) WithGroup(string) slog.Handler      { return c }

func (c *logCapture) byMsg(msg string) []capturedRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []capturedRecord
	for _, r := range c.records {
		if r.msg == msg {
			out = append(out, r)
		}
	}
	return out
}

func quotedVoice() *QuotedMessage {
	raw := &waE2E.Message{AudioMessage: &waE2E.AudioMessage{PTT: proto.Bool(true)}}
	return &QuotedMessage{
		Quote: Quote{ID: "VOICE99", Sender: friend, Raw: raw},
		Voice: raw.AudioMessage,
	}
}

func TestProbeDisabledByDefault(t *testing.T) {
	e := newEnv(t)
	logs := &logCapture{}
	e.bot.Log = slog.New(logs)

	cmd := e.msg(friend, true, "!probe")
	cmd.Quoted = quotedVoice()
	e.send(cmd)
	e.send(e.msg(friend, true, "!probe"))

	if len(e.wa.replies) != 0 {
		t.Fatalf("expected no replies when experiments disabled, got %+v", e.wa.replies)
	}
	if got := logs.byMsg("probe-tx"); len(got) != 0 {
		t.Fatalf("expected no probe-tx logs when disabled, got %+v", got)
	}
}

func TestProbeNonOwnerRejected(t *testing.T) {
	e := newEnv(t)
	logs := &logCapture{}
	e.bot.Log = slog.New(logs)
	prober := &fakeProber{}
	e.bot.Experiments = &Experiment{
		Prober: prober,
		Sleep:  func(context.Context, time.Duration) error { return nil },
	}

	cmd := e.msg(friend, false, "!probe")
	cmd.Quoted = quotedVoice()
	e.send(cmd)

	if len(e.wa.replies) != 0 {
		t.Fatalf("non-owner got reply: %+v", e.wa.replies)
	}
	if calls := prober.snapshot(); len(calls) != 0 {
		t.Fatalf("non-owner triggered probe: %+v", calls)
	}
	if got := logs.byMsg("probe-tx"); len(got) != 0 {
		t.Fatalf("non-owner logged probe-tx: %+v", got)
	}
}

func TestProbeRequiresQuotedVoiceNote(t *testing.T) {
	e := newEnv(t)
	prober := &fakeProber{}
	e.bot.Experiments = &Experiment{
		Prober: prober,
		Sleep:  func(context.Context, time.Duration) error { return nil },
	}

	// No quote at all.
	e.send(e.msg(friend, true, "!probe"))
	if r := e.wa.last(t); !strings.Contains(r.text, "Reply to a voice note") {
		t.Fatalf("expected helpful reply when no quote, got %+v", r)
	}

	// Quoting a non-voice message.
	cmd := e.msg(friend, true, "!probe")
	cmd.Quoted = &QuotedMessage{
		Quote: Quote{ID: "TEXT1", Sender: friend, Raw: &waE2E.Message{Conversation: proto.String("hi")}},
	}
	e.send(cmd)
	if len(e.wa.replies) != 2 || !strings.Contains(e.wa.last(t).text, "Reply to a voice note") {
		t.Fatalf("expected helpful reply when quoting non-voice, got %+v", e.wa.replies)
	}

	if calls := prober.snapshot(); len(calls) != 0 {
		t.Fatalf("probe must not run without quoted voice note: %+v", calls)
	}
}

func TestProbeSendsV1ThroughV6InOrderAndLogs(t *testing.T) {
	e := newEnv(t)
	logs := &logCapture{}
	e.bot.Log = slog.New(logs)
	prober := &fakeProber{}

	var (
		sleepMu sync.Mutex
		sleeps  []time.Duration
	)
	done := make(chan struct{})
	e.bot.Experiments = &Experiment{
		Prober: prober,
		Sleep: func(_ context.Context, d time.Duration) error {
			sleepMu.Lock()
			sleeps = append(sleeps, d)
			sleepMu.Unlock()
			return nil
		},
		OnDone: func() { close(done) },
	}

	qv := quotedVoice()
	cmd := e.msg(friend, true, "!PROBE")
	cmd.Quoted = qv
	e.send(cmd)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("probe did not finish")
	}

	wantOrder := []ProbeVariant{ProbeV1, ProbeV2, ProbeV3, ProbeV4, ProbeV5, ProbeV6}
	calls := prober.snapshot()
	if len(calls) != len(wantOrder) {
		t.Fatalf("got %d probe calls, want %d: %+v", len(calls), len(wantOrder), calls)
	}
	for i, want := range wantOrder {
		c := calls[i]
		if c.variant != want || c.chat != friend || c.quote.ID != qv.ID || c.quote.Sender != qv.Sender || c.quote.Raw != qv.Raw {
			t.Fatalf("call[%d] = %+v, want variant %s quoting %+v in %v", i, c, want, qv.Quote, friend)
		}
	}

	sleepMu.Lock()
	if len(sleeps) != len(wantOrder)-1 {
		t.Fatalf("got %d sleeps, want %d: %v", len(sleeps), len(wantOrder)-1, sleeps)
	}
	for i, d := range sleeps {
		if d != ProbeInterval {
			t.Fatalf("sleep[%d] = %v, want %v", i, d, ProbeInterval)
		}
	}
	sleepMu.Unlock()

	txLogs := logs.byMsg("probe-tx")
	if len(txLogs) != len(wantOrder) {
		t.Fatalf("got %d probe-tx logs, want %d: %+v", len(txLogs), len(wantOrder), txLogs)
	}
	for i, want := range wantOrder {
		r := txLogs[i]
		if got := r.attrs["variant"]; got != string(want) {
			t.Errorf("log[%d].variant = %v, want %s", i, got, want)
		}
		if got := r.attrs["id"]; got != "SENT-"+string(want) {
			t.Errorf("log[%d].id = %v, want SENT-%s", i, got, want)
		}
		if got := r.attrs["chat"]; got != friend {
			t.Errorf("log[%d].chat = %v, want %v", i, got, friend)
		}
	}
}

func TestProbeWorksInGroupChatAndRespectsCancellation(t *testing.T) {
	e := newEnv(t)
	logs := &logCapture{}
	e.bot.Log = slog.New(logs)
	prober := &fakeProber{}
	group := types.NewJID("120363000000", types.GroupServer)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sleepCount := 0
	done := make(chan struct{})
	e.bot.Experiments = &Experiment{
		Prober:   prober,
		Interval: 5 * time.Second,
		Sleep: func(ctx context.Context, d time.Duration) error {
			if d != 5*time.Second {
				t.Errorf("sleep interval = %v, want 5s", d)
			}
			sleepCount++
			if sleepCount == 2 {
				cancel()
				return ctx.Err()
			}
			return nil
		},
		OnDone: func() { close(done) },
	}

	cmd := e.msg(group, true, "!probe")
	cmd.IsGroup = true
	cmd.Quoted = quotedVoice()
	e.bot.Handle(ctx, cmd)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("probe did not stop after cancellation")
	}

	calls := prober.snapshot()
	if len(calls) != 2 || calls[0].variant != ProbeV1 || calls[1].variant != ProbeV2 || calls[0].chat != group {
		t.Fatalf("unexpected calls after cancel: %+v", calls)
	}
	if aborted := logs.byMsg("probe-tx aborted"); len(aborted) != 1 {
		t.Fatalf("expected 1 probe-tx aborted log, got %+v", aborted)
	}
}

func TestProbeContinuesAfterSingleVariantError(t *testing.T) {
	e := newEnv(t)
	logs := &logCapture{}
	e.bot.Log = slog.New(logs)
	prober := &fakeProber{failFor: map[ProbeVariant]error{ProbeV2: errors.New("temporary send error")}}

	done := make(chan struct{})
	e.bot.Experiments = &Experiment{
		Prober: prober,
		Sleep:  func(context.Context, time.Duration) error { return nil },
		OnDone: func() { close(done) },
	}

	cmd := e.msg(friend, true, "!probe")
	cmd.Quoted = quotedVoice()
	e.send(cmd)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("probe did not finish")
	}

	if calls := prober.snapshot(); len(calls) != 6 {
		t.Fatalf("expected all 6 variants attempted, got %d", len(calls))
	}
	if tx := logs.byMsg("probe-tx"); len(tx) != 5 {
		t.Fatalf("expected 5 probe-tx logs, got %d", len(tx))
	}
	if failed := logs.byMsg("probe-tx failed"); len(failed) != 1 || failed[0].attrs["variant"] != string(ProbeV2) {
		t.Fatalf("expected 1 probe-tx failed log for V2, got %+v", failed)
	}
}

func TestProbeDoesNotInterfereWithNormalBotAndCoordFlows(t *testing.T) {
	e, co, tr := coordEnv(t)
	prober := &fakeProber{}
	e.bot.Experiments = &Experiment{
		Prober: prober,
		Sleep:  func(context.Context, time.Duration) error { return nil },
	}
	_ = e.bot.Config.Update(func(c *config.Config) { c.Transcription.Global = true })

	// Voice note still transcribes through coordinator.
	e.send(e.voice(friend, false))
	if co.acquired != 1 || len(tr.got) != 1 || e.wa.tagged != 1 {
		t.Fatalf("normal voice flow affected: acquired=%d tr=%d tagged=%d", co.acquired, len(tr.got), e.wa.tagged)
	}

	// Peer claim and tagged transcription still route to coordinator.
	claim := e.msg(friend, false, "")
	claim.Claim = &ClaimInfo{VoiceID: "V1", Chat: friend}
	e.send(claim)

	tagged := e.msg(friend, false, "🎤 hi")
	tagged.TranscriptionOf = "V2"
	e.send(tagged)

	if len(co.claims) != 1 || co.claims[0] != "V1" || len(co.transcr) != 1 || co.transcr[0] != "V2" {
		t.Fatalf("coord observation affected: claims=%v transcr=%v", co.claims, co.transcr)
	}
	if len(prober.snapshot()) != 0 {
		t.Fatalf("normal traffic triggered probe: %+v", prober.snapshot())
	}
}
