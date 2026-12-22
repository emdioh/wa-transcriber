package bot

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"

	"github.com/emdioh/wa-transcriber/internal/config"
)

type selfFakeWA struct {
	*metaFakeWA
	selfMu   sync.Mutex
	selfSent []string
	selfErr  error
}

func (s *selfFakeWA) SendSelf(_ context.Context, text string) error {
	s.selfMu.Lock()
	defer s.selfMu.Unlock()
	if s.selfErr != nil {
		return s.selfErr
	}
	s.selfSent = append(s.selfSent, text)
	return nil
}

func (s *selfFakeWA) selfMessages() []string {
	s.selfMu.Lock()
	defer s.selfMu.Unlock()
	out := make([]string, len(s.selfSent))
	copy(out, s.selfSent)
	return out
}

func newDeliveryEnv(t *testing.T) (*env, *selfFakeWA, *fakeTr) {
	t.Helper()
	e, mw := newTChatsEnv(t)
	sw := &selfFakeWA{metaFakeWA: mw}
	tr := &fakeTr{text: "hello world"}
	e.bot.WA = sw
	e.bot.Transcriber = tr
	e.bot.Transcripts = NewTranscriptStore()
	e.bot.Transcripts.SetNow(func() time.Time { return e.clock })
	_ = e.bot.Config.Update(func(c *config.Config) { c.Transcription.Global = true })
	return e, sw, tr
}

func TestDeliveryChatDefaultAndRecordsTranscript(t *testing.T) {
	e, sw, _ := newDeliveryEnv(t)
	sw.names[friend] = "Anna"
	v := e.voice(friend, false)
	v.SenderName = "Anna"
	v.SenderJID = friend.String()
	e.send(v)

	if len(e.wa.replies) != 1 || e.wa.replies[0].chat != friend || e.wa.replies[0].text != TranscriptionPrefix+"hello world" {
		t.Fatalf("replies = %+v", e.wa.replies)
	}
	if len(sw.selfMessages()) != 0 {
		t.Fatalf("unexpected self-chat messages: %v", sw.selfMessages())
	}
	entries := e.bot.Transcripts.List(0)
	if len(entries) != 1 {
		t.Fatalf("transcripts = %+v", entries)
	}
	if entries[0].ChatKey != friend.String() || entries[0].ChatName != "Anna" ||
		entries[0].SenderName != "Anna" || entries[0].Delivery != config.DeliveryChat ||
		entries[0].Text != "hello world" || entries[0].OnDemand {
		t.Fatalf("entry = %+v", entries[0])
	}
}

func TestDeliverySelfGroupDMAndSelfChat(t *testing.T) {
	e, sw, _ := newDeliveryEnv(t)
	group := types.NewJID("120363000001", types.GroupServer)
	alice := types.NewJID("393334444444", types.DefaultUserServer)
	sw.names[group] = "Weekend Trip"
	sw.names[friend] = "Anna"

	_ = e.bot.Config.Update(func(c *config.Config) {
		c.Transcription.Delivery = config.DeliverySelf
	})

	// 1. Group message with known sender name -> self-chat with sender + group context; no group reply.
	vg := e.voice(group, false)
	vg.IsGroup = true
	vg.Sender = alice
	vg.SenderJID = alice.String()
	vg.SenderName = "Alice"
	e.send(vg)

	if len(e.wa.replies) != 0 {
		t.Fatalf("self delivery must not reply in group chat: %+v", e.wa.replies)
	}
	msgs := sw.selfMessages()
	if len(msgs) != 1 || msgs[0] != "🎤 From Alice in Weekend Trip:\nhello world" {
		t.Fatalf("self messages = %q", msgs)
	}

	// 2. Group message in Italian with unknown sender name -> phone fallback + Italian wording.
	_ = e.bot.Config.Update(func(c *config.Config) { c.Language = "it" })
	vg2 := e.voice(group, false)
	vg2.IsGroup = true
	vg2.Sender = alice
	vg2.SenderJID = alice.String()
	e.send(vg2)
	msgs = sw.selfMessages()
	if len(msgs) != 2 || msgs[1] != "🎤 Da +393334444444 in Weekend Trip:\nhello world" {
		t.Fatalf("Italian group self message = %q", msgs[1])
	}

	// 3. DM message (sender == chat name) -> no redundant "From Anna in Anna".
	_ = e.bot.Config.Update(func(c *config.Config) { c.Language = "en" })
	vdm := e.voice(friend, false)
	vdm.Sender = friend
	vdm.SenderJID = friend.String()
	vdm.SenderName = "Anna"
	e.send(vdm)
	msgs = sw.selfMessages()
	if len(msgs) != 3 || msgs[2] != "🎤 From Anna:\nhello world" {
		t.Fatalf("DM self message = %q", msgs[2])
	}

	// 4. Voice note already in self-chat -> normal reply in self-chat, no forwarding header.
	vself := e.voice(me, true)
	e.send(vself)
	if len(e.wa.replies) != 1 || e.wa.replies[0].chat != me || e.wa.replies[0].text != TranscriptionPrefix+"hello world" {
		t.Fatalf("self-chat voice note should reply normally: %+v", e.wa.replies)
	}
	if len(sw.selfMessages()) != 3 {
		t.Fatalf("self-chat voice note must not also call SendSelf: %v", sw.selfMessages())
	}
}

func TestDeliveryPerChatOverrideAndAltKey(t *testing.T) {
	e, sw, _ := newDeliveryEnv(t)
	sw.lidToPN[friendL] = friend
	sw.names[friend] = "Anna"

	_ = e.bot.Config.Update(func(c *config.Config) {
		c.Transcription.Delivery = config.DeliveryChat
		c.Transcription.ChatDelivery = map[string]string{
			friendL.String(): config.DeliverySelf,
		}
	})

	v := e.voice(friend, false)
	v.ChatAlt = friendL
	e.send(v)

	if len(e.wa.replies) != 0 {
		t.Fatalf("per-chat self override posted to original chat: %+v", e.wa.replies)
	}
	if msgs := sw.selfMessages(); len(msgs) != 1 || !strings.Contains(msgs[0], "Anna") {
		t.Fatalf("self messages = %q", msgs)
	}
}

func TestDeliveryLocalDoesNotPostToWhatsApp(t *testing.T) {
	e, sw, _ := newDeliveryEnv(t)
	sw.names[friend] = "Anna"
	_ = e.bot.Config.Update(func(c *config.Config) {
		c.Transcription.Delivery = config.DeliveryLocal
	})

	e.send(e.voice(friend, false))

	if len(e.wa.replies) != 0 || len(sw.selfMessages()) != 0 {
		t.Fatalf("local delivery must not send any WhatsApp message: replies=%+v self=%v", e.wa.replies, sw.selfMessages())
	}
	if e.bot.Status.Snapshot().LastTranscription.IsZero() {
		t.Fatal("local delivery should update LastTranscription status")
	}
	entries := e.bot.Transcripts.List(0)
	if len(entries) != 1 || entries[0].Delivery != config.DeliveryLocal || entries[0].Text != "hello world" {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestDeliverySelfFailureNeverFallsBackToOriginalChat(t *testing.T) {
	t.Run("SendSelf error", func(t *testing.T) {
		e, sw, _ := newDeliveryEnv(t)
		sw.selfErr = errors.New("not connected")
		_ = e.bot.Config.Update(func(c *config.Config) {
			c.Transcription.Delivery = config.DeliverySelf
		})

		e.send(e.voice(friend, false))

		if len(e.wa.replies) != 0 {
			t.Fatalf("must NEVER fall back to posting in original chat: %+v", e.wa.replies)
		}
		if entries := e.bot.Transcripts.List(0); len(entries) != 1 || entries[0].Text != "hello world" {
			t.Fatalf("transcription must still be saved in TranscriptStore: %+v", entries)
		}
	})

	t.Run("Messenger without SelfMessenger", func(t *testing.T) {
		e := newEnv(t) // fakeWA does not implement SelfMessenger
		e.bot.Transcriber = &fakeTr{text: "secret note"}
		e.bot.Transcripts = NewTranscriptStore()
		_ = e.bot.Config.Update(func(c *config.Config) {
			c.Transcription.Global = true
			c.Transcription.Delivery = config.DeliverySelf
		})

		e.send(e.voice(friend, false))

		if len(e.wa.replies) != 0 {
			t.Fatalf("must NEVER fall back to posting in original chat: %+v", e.wa.replies)
		}
		if entries := e.bot.Transcripts.List(0); len(entries) != 1 || entries[0].Text != "secret note" {
			t.Fatalf("transcription must still be saved in TranscriptStore: %+v", entries)
		}
	})
}

func TestDeliveryPrivateSkipsCoordination(t *testing.T) {
	for _, mode := range []string{config.DeliverySelf, config.DeliveryLocal} {
		t.Run(mode, func(t *testing.T) {
			e, _, _ := newDeliveryEnv(t)
			co := &fakeCoord{lease: false, stillMine: false} // would suppress if called
			e.bot.Coord = co
			_ = e.bot.Config.Update(func(c *config.Config) {
				c.Transcription.Delivery = mode
			})

			e.send(e.voice(friend, false))

			if co.acquired != 0 {
				t.Fatalf("mode %q should skip coordination, acquired=%d", mode, co.acquired)
			}
			if len(e.bot.Transcripts.List(0)) != 1 {
				t.Fatalf("mode %q should still transcribe and store locally", mode)
			}
		})
	}
}

func TestOnDemandTCommandRespectsDelivery(t *testing.T) {
	e, sw, _ := newDeliveryEnv(t)
	group := types.NewJID("120363000001", types.GroupServer)
	alice := types.NewJID("393334444444", types.DefaultUserServer)
	sw.names[group] = "Team"
	sw.names[alice] = "Alice"

	_ = e.bot.Config.Update(func(c *config.Config) {
		c.Transcription.Global = false
		c.Transcription.Delivery = config.DeliverySelf
	})

	cmd := e.msg(group, true, "!t")
	cmd.IsGroup = true
	cmd.Quoted = &QuotedMessage{
		Quote: Quote{ID: "V1", Sender: alice},
		Voice: &waE2E.AudioMessage{PTT: new(true)},
	}
	e.send(cmd)

	if len(e.wa.replies) != 0 {
		t.Fatalf("!t under self delivery must not post in group: %+v", e.wa.replies)
	}
	msgs := sw.selfMessages()
	if len(msgs) != 1 || msgs[0] != "🎤 From Alice in Team:\nhello world" {
		t.Fatalf("self messages = %q", msgs)
	}
	entries := e.bot.Transcripts.List(0)
	if len(entries) != 1 || !entries[0].OnDemand || entries[0].SenderName != "Alice" || entries[0].ChatName != "Team" {
		t.Fatalf("entry = %+v", entries)
	}
}

func TestStatusTextShowsDeliveryMode(t *testing.T) {
	e := newEnv(t)
	if got := e.bot.statusText(); !strings.Contains(got, "• Delivery: original chat\n") {
		t.Fatalf("default status missing delivery:\n%s", got)
	}
	_ = e.bot.Config.Update(func(c *config.Config) {
		c.Transcription.Delivery = config.DeliverySelf
		c.Transcription.ChatDelivery = map[string]string{friend.String(): config.DeliveryLocal}
	})
	if got := e.bot.statusText(); !strings.Contains(got, "• Delivery: self-chat\n") || !strings.Contains(got, "1 chat override(s)") {
		t.Fatalf("self status:\n%s", got)
	}
	_ = e.bot.Config.Update(func(c *config.Config) {
		c.Language = "it"
		c.Transcription.Delivery = config.DeliveryLocal
	})
	if got := e.bot.statusText(); !strings.Contains(got, "• Consegna: solo web UI\n") {
		t.Fatalf("Italian local status:\n%s", got)
	}
}
