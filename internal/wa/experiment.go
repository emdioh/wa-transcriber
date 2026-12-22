package wa

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/emdioh/wa-transcriber/internal/bot"
)

// ErrExperimentsDisabled is returned when a probe send is attempted while
// WAT_EXPERIMENTS=1 is not enabled.
var ErrExperimentsDisabled = errors.New("experiments disabled")

type reactionBuilder func(chat, sender types.JID, id types.MessageID, reaction string) *waE2E.Message
type messageSender func(ctx context.Context, to types.JID, msg *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error)

// SendProbe sends one M2 experiment probe variant quoting/targeting q in chat
// and returns the sent message ID.
func (c *Client) SendProbe(ctx context.Context, chat types.JID, q bot.Quote, variant bot.ProbeVariant) (string, error) {
	if !c.opts.Experiments {
		return "", ErrExperimentsDisabled
	}
	return sendProbe(ctx, c.cli.BuildReaction, c.cli.SendMessage, chat, q, variant)
}

func sendProbe(ctx context.Context, buildReaction reactionBuilder, send messageSender, chat types.JID, q bot.Quote, variant bot.ProbeVariant) (string, error) {
	msg, err := buildProbeMessage(buildReaction, chat, q, variant)
	if err != nil {
		return "", err
	}
	resp, err := send(ctx, chat, msg)
	if err != nil {
		return "", err
	}
	return resp.ID, nil
}

func buildProbeMessage(buildReaction reactionBuilder, chat types.JID, q bot.Quote, variant bot.ProbeVariant) (*waE2E.Message, error) {
	switch variant {
	case bot.ProbeV1:
		msg := buildReaction(chat, q.Sender, q.ID, "")
		if r := msg.GetReactionMessage(); r != nil {
			r.GroupingKey = proto.String(ClaimGroupingKey)
		}
		return msg, nil
	case bot.ProbeV2:
		return buildReaction(chat, q.Sender, q.ID, ""), nil
	case bot.ProbeV3:
		return probeReply(q, "probe V3", func(ci *waE2E.ContextInfo) {
			ci.ConversionSource = proto.String(TagSource)
		}), nil
	case bot.ProbeV4:
		return probeReply(q, "probe V4", func(ci *waE2E.ContextInfo) {
			ci.ConversionData = []byte(TagSource)
		}), nil
	case bot.ProbeV5:
		return probeReply(q, "probe V5", func(ci *waE2E.ContextInfo) {
			ci.EntryPointConversionSource = proto.String(TagSource)
		}), nil
	case bot.ProbeV6:
		return probeReply(q, "probe V6", nil), nil
	default:
		return nil, fmt.Errorf("unknown probe variant %q", variant)
	}
}

func probeReply(q bot.Quote, text string, decorate func(*waE2E.ContextInfo)) *waE2E.Message {
	ci := &waE2E.ContextInfo{
		StanzaID:      proto.String(q.ID),
		QuotedMessage: q.Raw,
	}
	if !q.Sender.IsEmpty() {
		ci.Participant = proto.String(q.Sender.ToNonAD().String())
	}
	if decorate != nil {
		decorate(ci)
	}
	return &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(text),
			ContextInfo: ci,
		},
	}
}

// logProbeRx logs incoming reaction and ContextInfo conversion fields when M2
// experiments are enabled.
func (c *Client) logProbeRx(v *events.Message) {
	logProbeRx(c.log, time.Now(), v)
}

func logProbeRx(log *slog.Logger, now time.Time, v *events.Message) {
	if v == nil || v.Message == nil {
		return
	}
	info := v.Info
	if info.Chat.Server == types.BroadcastServer || info.Chat.Server == types.NewsletterServer {
		return
	}
	if log == nil {
		log = slog.Default()
	}
	var latencyMS int64
	if !info.Timestamp.IsZero() {
		latencyMS = now.Sub(info.Timestamp).Milliseconds()
	}
	msg := v.Message
	if r := msg.GetReactionMessage(); r != nil {
		gk := r.GetGroupingKey()
		text := r.GetText()
		variant := "reaction"
		field := "ReactionMessage.Text"
		value := text
		switch {
		case text == "" && gk == ClaimGroupingKey:
			variant = string(bot.ProbeV1)
			field = "ReactionMessage.GroupingKey"
			value = gk
		case text == "" && gk == "":
			variant = string(bot.ProbeV2)
			field = "ReactionMessage.Text"
			value = ""
		case text == "" && gk != "":
			field = "ReactionMessage.GroupingKey"
			value = gk
		}
		attrs := []any{
			"variant", variant,
			"field", field,
			"value", value,
			"id", info.ID,
			"chat", info.Chat,
			"from_me", info.IsFromMe,
			"sender", info.Sender,
			"sender_alt", info.SenderAlt,
			"is_edit", v.IsEdit,
			"latency_ms", latencyMS,
		}
		if gk != "" {
			attrs = append(attrs, "grouping_key", gk)
		}
		if tid := r.GetKey().GetID(); tid != "" {
			attrs = append(attrs, "target_id", tid)
		}
		log.Info("probe-rx", attrs...)
	}
	if ci := messageContextInfo(msg); ci != nil {
		if src := ci.GetConversionSource(); src != "" {
			log.Info("probe-rx",
				"variant", string(bot.ProbeV3),
				"field", "ContextInfo.ConversionSource",
				"value", src,
				"id", info.ID,
				"chat", info.Chat,
				"from_me", info.IsFromMe,
				"sender", info.Sender,
				"sender_alt", info.SenderAlt,
				"is_edit", v.IsEdit,
				"stanza_id", ci.GetStanzaID(),
				"latency_ms", latencyMS,
			)
		}
		if data := ci.GetConversionData(); len(data) > 0 {
			log.Info("probe-rx",
				"variant", string(bot.ProbeV4),
				"field", "ContextInfo.ConversionData",
				"value", string(data),
				"id", info.ID,
				"chat", info.Chat,
				"latency_ms", latencyMS,
			)
		}
		if ep := ci.GetEntryPointConversionSource(); ep != "" {
			log.Info("probe-rx",
				"variant", string(bot.ProbeV5),
				"field", "ContextInfo.EntryPointConversionSource",
				"value", ep,
				"id", info.ID,
				"chat", info.Chat,
				"latency_ms", latencyMS,
			)
		}
	}
}

func messageContextInfo(msg *waE2E.Message) *waE2E.ContextInfo {
	if msg == nil {
		return nil
	}
	if ext := msg.GetExtendedTextMessage(); ext != nil {
		return ext.GetContextInfo()
	}
	if a := msg.GetAudioMessage(); a != nil {
		return a.GetContextInfo()
	}
	if img := msg.GetImageMessage(); img != nil {
		return img.GetContextInfo()
	}
	if vid := msg.GetVideoMessage(); vid != nil {
		return vid.GetContextInfo()
	}
	if doc := msg.GetDocumentMessage(); doc != nil {
		return doc.GetContextInfo()
	}
	return nil
}
