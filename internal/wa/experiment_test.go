package wa

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/emdioh/wa-transcriber/internal/bot"
)

type capturedLog struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

type testLogHandler struct {
	mu      sync.Mutex
	records []capturedLog
}

func (h *testLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *testLogHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := map[string]any{}
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, capturedLog{level: r.Level, msg: r.Message, attrs: attrs})
	h.mu.Unlock()
	return nil
}

func (h *testLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *testLogHandler) WithGroup(string) slog.Handler      { return h }

func (h *testLogHandler) probeRx() []capturedLog {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []capturedLog
	for _, r := range h.records {
		if r.msg == "probe-rx" {
			out = append(out, r)
		}
	}
	return out
}

func TestSendProbeDisabledByDefault(t *testing.T) {
	c := &Client{}
	_, err := c.SendProbe(context.Background(), friend, bot.Quote{ID: "V1", Sender: friend}, bot.ProbeV1)
	if !errors.Is(err, ErrExperimentsDisabled) {
		t.Fatalf("got err = %v, want ErrExperimentsDisabled", err)
	}
}

func TestBuildProbeMessageVariantsV1ToV6(t *testing.T) {
	meCopy := me
	cli := whatsmeow.NewClient(&store.Device{ID: &meCopy}, nil)
	rawVoice := &waE2E.Message{AudioMessage: &waE2E.AudioMessage{PTT: proto.Bool(true)}}
	q := bot.Quote{ID: "VOICE1", Sender: friend, Raw: rawVoice}
	group := types.NewJID("120363000001", types.GroupServer)

	t.Run("V1 empty reaction with GroupingKey", func(t *testing.T) {
		msg, err := buildProbeMessage(cli.BuildReaction, group, q, bot.ProbeV1)
		if err != nil {
			t.Fatal(err)
		}
		if msg.GetExtendedTextMessage() != nil {
			t.Fatalf("V1 must not set ExtendedTextMessage: %+v", msg)
		}
		r := msg.GetReactionMessage()
		if r == nil {
			t.Fatal("V1 missing ReactionMessage")
		}
		if r.GetText() != "" {
			t.Errorf("V1 reaction text = %q, want empty", r.GetText())
		}
		if r.GetGroupingKey() != ClaimGroupingKey {
			t.Errorf("V1 grouping key = %q, want %q", r.GetGroupingKey(), ClaimGroupingKey)
		}
		k := r.GetKey()
		if k.GetID() != "VOICE1" || k.GetRemoteJID() != group.String() || k.GetFromMe() || k.GetParticipant() != friend.ToNonAD().String() {
			t.Errorf("V1 key = %+v", k)
		}
	})

	t.Run("V2 empty reaction without GroupingKey", func(t *testing.T) {
		msg, err := buildProbeMessage(cli.BuildReaction, friend, q, bot.ProbeV2)
		if err != nil {
			t.Fatal(err)
		}
		r := msg.GetReactionMessage()
		if r == nil {
			t.Fatal("V2 missing ReactionMessage")
		}
		if r.GetText() != "" {
			t.Errorf("V2 reaction text = %q, want empty", r.GetText())
		}
		if r.GroupingKey != nil {
			t.Errorf("V2 GroupingKey must be nil, got %q", r.GetGroupingKey())
		}
		if r.GetKey().GetID() != "VOICE1" || r.GetKey().GetRemoteJID() != friend.String() || r.GetKey().GetFromMe() {
			t.Errorf("V2 key = %+v", r.GetKey())
		}
	})

	replyCases := []struct {
		variant  bot.ProbeVariant
		wantText string
		wantSrc  string
		wantData []byte
		wantEP   string
	}{
		{bot.ProbeV3, "probe V3", TagSource, nil, ""},
		{bot.ProbeV4, "probe V4", "", []byte(TagSource), ""},
		{bot.ProbeV5, "probe V5", "", nil, TagSource},
		{bot.ProbeV6, "probe V6", "", nil, ""},
	}
	for _, tc := range replyCases {
		t.Run(string(tc.variant), func(t *testing.T) {
			msg, err := buildProbeMessage(cli.BuildReaction, friend, q, tc.variant)
			if err != nil {
				t.Fatal(err)
			}
			if msg.GetReactionMessage() != nil {
				t.Fatalf("%s must not set ReactionMessage", tc.variant)
			}
			ext := msg.GetExtendedTextMessage()
			if ext == nil {
				t.Fatalf("%s missing ExtendedTextMessage", tc.variant)
			}
			if ext.GetText() != tc.wantText {
				t.Errorf("text = %q, want %q", ext.GetText(), tc.wantText)
			}
			ci := ext.GetContextInfo()
			if ci == nil {
				t.Fatalf("%s missing ContextInfo", tc.variant)
			}
			if ci.GetStanzaID() != "VOICE1" || ci.GetParticipant() != friend.ToNonAD().String() || ci.GetQuotedMessage() != rawVoice {
				t.Errorf("quote fields = %+v", ci)
			}
			if ci.GetConversionSource() != tc.wantSrc {
				t.Errorf("ConversionSource = %q, want %q", ci.GetConversionSource(), tc.wantSrc)
			}
			if !bytes.Equal(ci.GetConversionData(), tc.wantData) {
				t.Errorf("ConversionData = %q, want %q", ci.GetConversionData(), tc.wantData)
			}
			if ci.GetEntryPointConversionSource() != tc.wantEP {
				t.Errorf("EntryPointConversionSource = %q, want %q", ci.GetEntryPointConversionSource(), tc.wantEP)
			}
		})
	}

	if _, err := buildProbeMessage(cli.BuildReaction, friend, q, bot.ProbeVariant("V99")); err == nil {
		t.Fatal("expected error for unknown variant")
	}
}

func TestSendProbeDispatchesAndReturnsID(t *testing.T) {
	meCopy := me
	cli := whatsmeow.NewClient(&store.Device{ID: &meCopy}, nil)
	q := bot.Quote{ID: "VOICE1", Sender: friend}

	var sentChat types.JID
	var sentMsg *waE2E.Message
	id, err := sendProbe(context.Background(), cli.BuildReaction, func(_ context.Context, to types.JID, msg *waE2E.Message, _ ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
		sentChat = to
		sentMsg = msg
		return whatsmeow.SendResponse{ID: "MSG-42"}, nil
	}, friend, q, bot.ProbeV3)
	if err != nil {
		t.Fatal(err)
	}
	if id != "MSG-42" || sentChat != friend || sentMsg.GetExtendedTextMessage().GetContextInfo().GetConversionSource() != TagSource {
		t.Fatalf("unexpected dispatch: id=%q chat=%v msg=%+v", id, sentChat, sentMsg)
	}

	wantErr := errors.New("network down")
	_, err = sendProbe(context.Background(), cli.BuildReaction, func(context.Context, types.JID, *waE2E.Message, ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
		return whatsmeow.SendResponse{}, wantErr
	}, friend, q, bot.ProbeV1)
	if !errors.Is(err, wantErr) {
		t.Fatalf("got err = %v, want %v", err, wantErr)
	}
}

func TestLogProbeRxVariantsAndReactions(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 10, 0, time.UTC)
	ts := now.Add(-1234 * time.Millisecond)

	cases := []struct {
		name        string
		evt         *events.Message
		wantCount   int
		wantVariant string
		wantField   string
		wantValue   string
		wantGK      string
	}{
		{
			name: "V1 empty reaction with claim grouping key",
			evt: &events.Message{
				Info: types.MessageInfo{
					MessageSource: types.MessageSource{Chat: friend, Sender: friend},
					ID:            "RX-V1", Timestamp: ts,
				},
				Message: &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
					Key:         &waCommon.MessageKey{RemoteJID: proto.String(friend.String()), ID: proto.String("VOICE1")},
					Text:        proto.String(""),
					GroupingKey: proto.String(ClaimGroupingKey),
				}},
			},
			wantCount:   1,
			wantVariant: "V1",
			wantField:   "ReactionMessage.GroupingKey",
			wantValue:   ClaimGroupingKey,
			wantGK:      ClaimGroupingKey,
		},
		{
			name: "V2 empty reaction without grouping key",
			evt: &events.Message{
				Info: types.MessageInfo{
					MessageSource: types.MessageSource{Chat: friend, Sender: friend},
					ID:            "RX-V2", Timestamp: ts,
				},
				Message: &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
					Key:  &waCommon.MessageKey{RemoteJID: proto.String(friend.String()), ID: proto.String("VOICE1")},
					Text: proto.String(""),
				}},
			},
			wantCount:   1,
			wantVariant: "V2",
			wantField:   "ReactionMessage.Text",
			wantValue:   "",
		},
		{
			name: "V3 ConversionSource",
			evt: &events.Message{
				Info: types.MessageInfo{
					MessageSource: types.MessageSource{Chat: friend, Sender: friend},
					ID:            "RX-V3", Timestamp: ts,
				},
				Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
					Text: proto.String("probe V3"),
					ContextInfo: &waE2E.ContextInfo{
						StanzaID:         proto.String("VOICE1"),
						ConversionSource: proto.String(TagSource),
					},
				}},
			},
			wantCount:   1,
			wantVariant: "V3",
			wantField:   "ContextInfo.ConversionSource",
			wantValue:   TagSource,
		},
		{
			name: "V4 ConversionData",
			evt: &events.Message{
				Info: types.MessageInfo{
					MessageSource: types.MessageSource{Chat: friend, Sender: friend},
					ID:            "RX-V4", Timestamp: ts,
				},
				Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
					Text: proto.String("probe V4"),
					ContextInfo: &waE2E.ContextInfo{
						StanzaID:       proto.String("VOICE1"),
						ConversionData: []byte(TagSource),
					},
				}},
			},
			wantCount:   1,
			wantVariant: "V4",
			wantField:   "ContextInfo.ConversionData",
			wantValue:   TagSource,
		},
		{
			name: "V5 EntryPointConversionSource",
			evt: &events.Message{
				Info: types.MessageInfo{
					MessageSource: types.MessageSource{Chat: friend, Sender: friend},
					ID:            "RX-V5", Timestamp: ts,
				},
				Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
					Text: proto.String("probe V5"),
					ContextInfo: &waE2E.ContextInfo{
						StanzaID:                   proto.String("VOICE1"),
						EntryPointConversionSource: proto.String(TagSource),
					},
				}},
			},
			wantCount:   1,
			wantVariant: "V5",
			wantField:   "ContextInfo.EntryPointConversionSource",
			wantValue:   TagSource,
		},
		{
			name: "non-empty reaction without grouping key",
			evt: &events.Message{
				Info: types.MessageInfo{
					MessageSource: types.MessageSource{Chat: friend, Sender: friend},
					ID:            "RX-EMOJI", Timestamp: ts,
				},
				Message: &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
					Key:  &waCommon.MessageKey{RemoteJID: proto.String(friend.String()), ID: proto.String("VOICE1")},
					Text: proto.String("👍"),
				}},
			},
			wantCount:   1,
			wantVariant: "reaction",
			wantField:   "ReactionMessage.Text",
			wantValue:   "👍",
		},
		{
			name: "non-empty reaction with grouping key",
			evt: &events.Message{
				Info: types.MessageInfo{
					MessageSource: types.MessageSource{Chat: friend, Sender: friend},
					ID:            "RX-EMOJI-GK", Timestamp: ts,
				},
				Message: &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
					Key:         &waCommon.MessageKey{RemoteJID: proto.String(friend.String()), ID: proto.String("VOICE1")},
					Text:        proto.String("❤️"),
					GroupingKey: proto.String("custom/gk"),
				}},
			},
			wantCount:   1,
			wantVariant: "reaction",
			wantField:   "ReactionMessage.Text",
			wantValue:   "❤️",
			wantGK:      "custom/gk",
		},
		{
			name: "V6 plain reply does not emit probe-rx",
			evt: &events.Message{
				Info: types.MessageInfo{
					MessageSource: types.MessageSource{Chat: friend, Sender: friend},
					ID:            "RX-V6", Timestamp: ts,
				},
				Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
					Text:        proto.String("probe V6"),
					ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("VOICE1")},
				}},
			},
			wantCount: 0,
		},
		{
			name: "plain conversation does not emit probe-rx",
			evt: &events.Message{
				Info: types.MessageInfo{
					MessageSource: types.MessageSource{Chat: friend, Sender: friend},
					ID:            "RX-TEXT", Timestamp: ts,
				},
				Message: &waE2E.Message{Conversation: proto.String("hello")},
			},
			wantCount: 0,
		},
		{
			name: "status broadcast ignored",
			evt: &events.Message{
				Info: types.MessageInfo{
					MessageSource: types.MessageSource{Chat: types.StatusBroadcastJID, Sender: friend},
					ID:            "RX-STATUS", Timestamp: ts,
				},
				Message: &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍")}},
			},
			wantCount: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &testLogHandler{}
			logProbeRx(slog.New(h), now, tc.evt)
			got := h.probeRx()
			if len(got) != tc.wantCount {
				t.Fatalf("got %d probe-rx records, want %d: %+v", len(got), tc.wantCount, got)
			}
			if tc.wantCount == 0 {
				return
			}
			a := got[0].attrs
			if a["variant"] != tc.wantVariant {
				t.Errorf("variant = %v, want %q", a["variant"], tc.wantVariant)
			}
			if a["field"] != tc.wantField {
				t.Errorf("field = %v, want %q", a["field"], tc.wantField)
			}
			if a["value"] != tc.wantValue {
				t.Errorf("value = %v, want %q", a["value"], tc.wantValue)
			}
			if a["id"] != tc.evt.Info.ID {
				t.Errorf("id = %v, want %q", a["id"], tc.evt.Info.ID)
			}
			if a["chat"] != tc.evt.Info.Chat {
				t.Errorf("chat = %v, want %v", a["chat"], tc.evt.Info.Chat)
			}
			if a["latency_ms"] != int64(1234) {
				t.Errorf("latency_ms = %v (%T), want int64(1234)", a["latency_ms"], a["latency_ms"])
			}
			if tc.wantGK != "" && a["grouping_key"] != tc.wantGK {
				t.Errorf("grouping_key = %v, want %q", a["grouping_key"], tc.wantGK)
			}
		})
	}
}

func TestClientConvertExperimentsSwitchAndPreservesNormalBehavior(t *testing.T) {
	ts := time.Now().Add(-500 * time.Millisecond)
	claimEvt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: friend, Sender: friend},
			ID:            "C1", Timestamp: ts,
		},
		Message: &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
			Key:         &waCommon.MessageKey{RemoteJID: proto.String(friend.String()), ID: proto.String("VOICE1")},
			Text:        proto.String(""),
			GroupingKey: proto.String(ClaimGroupingKey),
		}},
	}
	taggedEvt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: friend, Sender: friend},
			ID:            "T1", Timestamp: ts,
		},
		Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String("🎤 hello"),
			ContextInfo: &waE2E.ContextInfo{
				StanzaID:         proto.String("VOICE2"),
				ConversionSource: proto.String(TagSource),
			},
		}},
	}
	reactionEvt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: friend, Sender: friend},
			ID:            "R1", Timestamp: ts,
		},
		Message: &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
			Key:  &waCommon.MessageKey{RemoteJID: proto.String(friend.String()), ID: proto.String("VOICE3")},
			Text: proto.String("👍"),
		}},
	}

	t.Run("disabled by default produces no probe-rx logs", func(t *testing.T) {
		h := &testLogHandler{}
		c := &Client{opts: Options{Experiments: false}, log: slog.New(h)}

		m1 := c.convert(claimEvt)
		m2 := c.convert(taggedEvt)
		m3 := c.convert(reactionEvt)

		if len(h.probeRx()) != 0 {
			t.Fatalf("expected no probe-rx logs when disabled, got %+v", h.probeRx())
		}
		if m1 == nil || m1.Claim == nil || m1.Claim.VoiceID != "VOICE1" {
			t.Fatalf("claim broken when disabled: %+v", m1)
		}
		if m2 == nil || m2.TranscriptionOf != "VOICE2" {
			t.Fatalf("transcription tag broken when disabled: %+v", m2)
		}
		if m3 == nil || m3.Claim != nil {
			t.Fatalf("ordinary reaction broken when disabled: %+v", m3)
		}
	})

	t.Run("enabled logs probe-rx without breaking Claim or TranscriptionOf", func(t *testing.T) {
		h := &testLogHandler{}
		gotMsgs := make(chan *bot.Message, 3)
		c := &Client{
			opts:      Options{Experiments: true},
			log:       slog.New(h),
			OnMessage: func(m *bot.Message) { gotMsgs <- m },
		}

		c.onEvent(claimEvt)
		c.onEvent(taggedEvt)
		c.onEvent(reactionEvt)

		received := map[string]*bot.Message{}
		for range 3 {
			select {
			case m := <-gotMsgs:
				received[m.ID] = m
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for OnMessage")
			}
		}

		if m := received["C1"]; m == nil || m.Claim == nil || m.Claim.VoiceID != "VOICE1" {
			t.Fatalf("claim broken when enabled: %+v", m)
		}
		if m := received["T1"]; m == nil || m.TranscriptionOf != "VOICE2" {
			t.Fatalf("transcription tag broken when enabled: %+v", m)
		}
		if m := received["R1"]; m == nil || m.Claim != nil {
			t.Fatalf("ordinary reaction broken when enabled: %+v", m)
		}

		logs := h.probeRx()
		if len(logs) != 3 {
			t.Fatalf("expected 3 probe-rx logs, got %d: %+v", len(logs), logs)
		}
		if logs[0].attrs["variant"] != "V1" || logs[1].attrs["variant"] != "V3" || logs[2].attrs["variant"] != "reaction" {
			t.Fatalf("unexpected probe-rx variants: %+v", logs)
		}
	})
}
