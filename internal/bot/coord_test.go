package bot

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/emdioh/wa-transcriber/internal/config"
)

// fakeCoord records what the bot reports and decides through Lease.
type fakeCoord struct {
	lease     bool // grant or refuse the lease
	stillMine bool
	claims    []string
	transcr   []string
	acquired  int
}

func (f *fakeCoord) Acquire(context.Context, Voice) Lease {
	f.acquired++
	if !f.lease {
		return nil
	}
	return fakeLease{f.stillMine}
}

func (f *fakeCoord) ObserveClaim(_ types.JID, voiceID string, _ types.JID, _ time.Time) {
	f.claims = append(f.claims, voiceID)
}

func (f *fakeCoord) ObserveTranscription(_ types.JID, voiceID string, _ types.JID) {
	f.transcr = append(f.transcr, voiceID)
}

func (f *fakeCoord) Counters() (uint64, uint64, uint64, string) { return 1, 2, 3, "observe-only" }

type fakeLease struct{ mine bool }

func (l fakeLease) StillMine() bool { return l.mine }

func coordEnv(t *testing.T) (*env, *fakeCoord, *fakeTr) {
	e := newEnv(t)
	co := &fakeCoord{lease: true, stillMine: true}
	tr := &fakeTr{text: "hello"}
	e.bot.Coord = co
	e.bot.Transcriber = tr
	return e, co, tr
}

func TestVoiceNotePostsTaggedWhenLeaseHolds(t *testing.T) {
	e, co, tr := coordEnv(t)
	_ = e.bot.Config.Update(func(c *config.Config) { c.Transcription.Global = true })
	e.bot.Handle(context.Background(), e.voice(me, false))
	if co.acquired != 1 || len(tr.got) != 1 {
		t.Fatalf("acquired=%d transcribed=%d", co.acquired, len(tr.got))
	}
	if e.wa.tagged != 1 {
		t.Fatalf("transcription not tagged: %+v", e.wa.replies)
	}
	if got := e.wa.last(t); !strings.HasPrefix(got.text, TranscriptionPrefix) {
		t.Fatalf("reply = %q", got.text)
	}
}

func TestVoiceNoteSkippedWhenPeerOwnsIt(t *testing.T) {
	e, co, tr := coordEnv(t)
	_ = e.bot.Config.Update(func(c *config.Config) { c.Transcription.Global = true })
	co.lease = false
	e.bot.Handle(context.Background(), e.voice(me, false))
	if len(tr.got) != 0 || len(e.wa.replies) != 0 {
		t.Fatalf("transcribed a peer's note: %+v", e.wa.replies)
	}
}

func TestVoiceNoteDroppedWhenLeaseLostMidway(t *testing.T) {
	e, co, tr := coordEnv(t)
	_ = e.bot.Config.Update(func(c *config.Config) { c.Transcription.Global = true })
	co.stillMine = false
	e.bot.Handle(context.Background(), e.voice(me, false))
	if len(tr.got) != 1 {
		t.Fatalf("expected one transcription attempt, got %d", len(tr.got))
	}
	if len(e.wa.replies) != 0 {
		t.Fatalf("posted despite losing the lease: %+v", e.wa.replies)
	}
}

func TestClaimsAndTaggedRepliesAreRoutedNotTreatedAsCommands(t *testing.T) {
	e, co, _ := coordEnv(t)
	_ = e.bot.Config.Update(func(c *config.Config) { c.Transcription.Global = true })

	claim := e.msg(friend, false, "")
	claim.Claim = &ClaimInfo{VoiceID: "VOICE1", Chat: friend}
	e.bot.Handle(context.Background(), claim)

	reply := e.msg(friend, false, "🎤 text")
	reply.TranscriptionOf = "VOICE2"
	e.bot.Handle(context.Background(), reply)

	if len(co.claims) != 1 || co.claims[0] != "VOICE1" {
		t.Fatalf("claims = %v", co.claims)
	}
	if len(co.transcr) != 1 || co.transcr[0] != "VOICE2" {
		t.Fatalf("transcriptions = %v", co.transcr)
	}
	if e.wa.tagged != 0 || len(e.wa.replies) != 0 {
		t.Fatalf("a coordination signal produced a reply: %+v", e.wa.replies)
	}
}

func TestOwnCoordinationMessagesIgnored(t *testing.T) {
	e, co, _ := coordEnv(t)
	claim := e.msg(friend, true, "")
	claim.Claim = &ClaimInfo{VoiceID: "VOICE3", Chat: friend}
	e.bot.Handle(context.Background(), claim)
	reply := e.msg(friend, true, "🎤 text")
	reply.TranscriptionOf = "VOICE4"
	e.bot.Handle(context.Background(), reply)
	if len(co.claims) != 0 || len(co.transcr) != 0 {
		t.Fatalf("own signals fed back: %v %v", co.claims, co.transcr)
	}
}

func TestCommandTranscribeBypassesCoordinator(t *testing.T) {
	e, co, tr := coordEnv(t)
	_ = e.bot.Config.Update(func(c *config.Config) { c.Transcription.Global = true })
	cmd := e.msg(me, true, "!t")
	cmd.Quoted = &QuotedMessage{Quote: Quote{ID: "VOICE5", Sender: friend}, Voice: e.voice(me, false).Voice}
	e.bot.Handle(context.Background(), cmd)
	if co.acquired != 0 {
		t.Fatal("!t must bypass coordination")
	}
	if len(tr.got) != 1 {
		t.Fatal("!t did not transcribe")
	}
}

func TestStatusShowsCoordinationCounters(t *testing.T) {
	e, _, _ := coordEnv(t)
	got := e.bot.statusText()
	if !strings.Contains(got, "Coordination: observe-only, claims 1, stood down 2, took over 3") {
		t.Fatalf("status = %s", got)
	}
}

func TestClaimUsesMessageChatAndCanonicalSender(t *testing.T) {
	e, _, _ := coordEnv(t)
	var gotChat, gotSender types.JID
	var gotVoice string
	e.bot.Coord = &captureCoord{
		onClaim: func(chat types.JID, voiceID string, from types.JID) {
			gotChat, gotVoice, gotSender = chat, voiceID, from
		},
	}
	lid := types.NewJID("123456789012345", types.HiddenUserServer)
	pn := types.NewJID("393471234567", types.DefaultUserServer)
	claim := e.msg(friend, false, "")
	claim.Sender = lid
	claim.Claim = &ClaimInfo{
		VoiceID: "VOICE9",
		Chat:    me, // remote key in 1-on-1 chat can differ from receiver's m.Chat
		Sender:  pn,
	}
	e.bot.Handle(context.Background(), claim)
	if gotChat != friend {
		t.Fatalf("ObserveClaim chat = %v, want %v", gotChat, friend)
	}
	if gotSender != pn {
		t.Fatalf("ObserveClaim sender = %v, want %v", gotSender, pn)
	}
	if gotVoice != "VOICE9" {
		t.Fatalf("ObserveClaim voice = %q, want VOICE9", gotVoice)
	}
}

type captureCoord struct {
	onClaim func(chat types.JID, voiceID string, from types.JID)
}

func (c *captureCoord) Acquire(context.Context, Voice) Lease { return nil }
func (c *captureCoord) ObserveClaim(chat types.JID, voiceID string, from types.JID, _ time.Time) {
	if c.onClaim != nil {
		c.onClaim(chat, voiceID, from)
	}
}
func (c *captureCoord) ObserveTranscription(types.JID, string, types.JID) {}
func (c *captureCoord) Counters() (uint64, uint64, uint64, string)        { return 0, 0, 0, "claim" }

func TestEmptyEnvelopeSameIDDoesNotShadowClaimOrTranscription(t *testing.T) {
	// Reproduces a whatsmeow group-E2EE dispatch sequence: an incoming group
	// stanza with both a SenderKeyDistributionMessage (<enc type="msg">) and
	// the real payload (<enc type="skmsg">) fires two events with the same ID.
	// The empty first envelope must not poison b.seen and drop the real signal.
	e, co, tr := coordEnv(t)
	_ = e.bot.Config.Update(func(c *config.Config) { c.Transcription.Global = true })

	// 1. Claim shadowed by an empty envelope with the same message ID.
	envClaim := e.msg(friend, false, "")
	envClaim.ID = "SHARED_CLAIM_ID"
	e.bot.Handle(context.Background(), envClaim)

	realClaim := e.msg(friend, false, "")
	realClaim.ID = "SHARED_CLAIM_ID"
	realClaim.Claim = &ClaimInfo{VoiceID: "VOICE_A", Chat: friend, Sender: friend}
	e.bot.Handle(context.Background(), realClaim)

	if len(co.claims) != 1 || co.claims[0] != "VOICE_A" {
		t.Fatalf("claims = %v, want [VOICE_A]", co.claims)
	}

	// 2. Tagged transcription shadowed by an empty envelope with the same ID.
	envReply := e.msg(friend, false, "")
	envReply.ID = "SHARED_REPLY_ID"
	e.bot.Handle(context.Background(), envReply)

	realReply := e.msg(friend, false, "🎤 hello")
	realReply.ID = "SHARED_REPLY_ID"
	realReply.TranscriptionOf = "VOICE_A"
	e.bot.Handle(context.Background(), realReply)

	if len(co.transcr) != 1 || co.transcr[0] != "VOICE_A" {
		t.Fatalf("transcriptions = %v, want [VOICE_A]", co.transcr)
	}

	// 3. Voice note shadowed by an empty envelope with the same ID.
	envVoice := e.msg(friend, false, "")
	envVoice.ID = "SHARED_VOICE_ID"
	e.bot.Handle(context.Background(), envVoice)

	realVoice := e.voice(friend, false)
	realVoice.ID = "SHARED_VOICE_ID"
	e.bot.Handle(context.Background(), realVoice)

	if len(tr.got) != 1 {
		t.Fatalf("transcribed = %d, want 1", len(tr.got))
	}
}
