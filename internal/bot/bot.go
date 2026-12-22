// Package bot decides what to do with each incoming WhatsApp message: run a
// !command or transcribe a voice note. It knows nothing about the WhatsApp
// connection itself; that is behind the Messenger interface.
package bot

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"golang.org/x/crypto/bcrypt"

	"github.com/emdioh/wa-transcriber/internal/config"
	"github.com/emdioh/wa-transcriber/internal/status"
)

const (
	// RecentWindow: older messages are replays (reconnection, offline queue).
	RecentWindow = 10 * time.Minute
	// StartMargin: messages from before start minus this are ignored.
	StartMargin = time.Minute
	// ResetConfirmWindow is how long "!reset confirm" is accepted.
	ResetConfirmWindow = time.Minute
	// MinPasswordLen for a user-chosen web UI password.
	MinPasswordLen = 8

	// TranscriptionPrefix starts every transcription reply.
	TranscriptionPrefix = "🎤 "
)

// Quote identifies a message a reply quotes.
type Quote struct {
	ID     string
	Sender types.JID
	Raw    *waE2E.Message
}

// Message is the part of an incoming WhatsApp message the bot cares about.
type Message struct {
	Chat types.JID
	// ChatAlt is the other addressing form (phone number <-> LID) of a direct
	// chat, when known. Settings are written under both.
	ChatAlt types.JID
	// ChatName is an optional display-name hint from the message envelope
	// (such as a direct contact's PushName) used when no contact-store name is known.
	ChatName string
	Sender   types.JID
	// SenderName is an optional human display name for the sender (contact name
	// or PushName).
	SenderName string
	// SenderJID is the canonical (phone-number when known) JID string of the
	// sender, falling back to Sender when empty.
	SenderJID string
	ID        string
	FromMe    bool
	IsGroup   bool
	IsEdit    bool
	Time      time.Time
	Text      string
	// Voice is set for voice notes.
	Voice *waE2E.AudioMessage
	// Claim is set when this message is a coordination claim (an empty
	// reaction carrying ClaimGroupingKey).
	Claim *ClaimInfo
	// TranscriptionOf is the voice-note ID when this message is a tagged
	// transcription reply from another instance.
	TranscriptionOf string
	// Quoted is the message this one replies to, if any.
	Quoted *QuotedMessage
	Raw    *waE2E.Message
}

// ClaimInfo describes a coordination claim seen in a chat.
type ClaimInfo struct {
	VoiceID string
	Chat    types.JID
	// Sender is the canonical (phone-number when known) JID of the claiming
	// peer, so crossing-claim ranks agree even when WhatsApp addresses group
	// senders by LID.
	Sender types.JID
}

// QuotedMessage is the replied-to message as embedded in the reply.
type QuotedMessage struct {
	Quote
	Voice *waE2E.AudioMessage
}

// AsQuote returns the Quote that replies to m.
func (m *Message) AsQuote() Quote { return Quote{ID: m.ID, Sender: m.Sender, Raw: m.Raw} }

func (m *Message) chatKeys() []string {
	keys := []string{m.Chat.ToNonAD().String()}
	if !m.ChatAlt.IsEmpty() {
		keys = append(keys, m.ChatAlt.ToNonAD().String())
	}
	return keys
}

// Messenger is what the bot needs from the WhatsApp connection.
type Messenger interface {
	// Reply posts text in chat, quoting q.
	Reply(ctx context.Context, chat types.JID, q Quote, text string) error
	// ReplyTagged posts the same reply carrying the coordination tag, so peer
	// instances know this voice note is already transcribed. Transcriptions
	// are always posted with it.
	ReplyTagged(ctx context.Context, chat types.JID, q Quote, text string) error
	// Delete revokes one of the owner's messages for everyone.
	Delete(ctx context.Context, chat types.JID, id string) error
	// IsSelfChat tells whether the owner is the only member of chat.
	IsSelfChat(ctx context.Context, chat types.JID) bool
}

// ChatMeta is an optional interface that a Messenger implementation (such as
// wa.Client) may satisfy to resolve canonical chat JIDs and human display names.
type ChatMeta interface {
	CanonicalChat(ctx context.Context, chat types.JID) types.JID
	ChatName(ctx context.Context, chat types.JID) string
}

// SelfMessenger is an optional interface that a Messenger implementation (such
// as wa.Client) may satisfy to send private messages to the owner's self-chat.
type SelfMessenger interface {
	SendSelf(ctx context.Context, text string) error
}

// NetIface is one network interface as !status shows it.
type NetIface struct {
	Name      string
	Kind      string
	SSID      string
	APClients int
	IPs       []string
}

// Network is what !status needs from the network manager. Defining it here
// keeps bot independent of the netmgr package.
type Network interface {
	Interfaces() []NetIface
}

// Lease is the coordinator's permission to post a transcription.
type Lease interface {
	// StillMine is checked right before posting: false when a peer won.
	StillMine() bool
}

// Coord decides which instance transcribes a voice note when several people
// run the transcriber in one chat. Nil disables coordination (single owner).
type Coord interface {
	// Acquire blocks until this instance should transcribe v (Lease) or
	// another instance is taking care of it (nil).
	Acquire(ctx context.Context, v Voice) Lease
	// ObserveClaim and ObserveTranscription feed peer signals in.
	ObserveClaim(chat types.JID, voiceID string, from types.JID, at time.Time)
	ObserveTranscription(chat types.JID, voiceID string, from types.JID)
	// Counters is a one-line summary for !status.
	Counters() (claims, stoodDown, tookOver uint64, mode string)
}

// Voice is a voice note to transcribe.
type Voice struct {
	Chat  types.JID
	Quote Quote
	Audio *waE2E.AudioMessage
	// FromMe: the owner sent the note (coordination skips the delay).
	FromMe bool
	// Seconds is the note length, used by the coordination watchdog.
	Seconds int
}

// ErrNotConfigured is returned by a Transcriber without provider/API key.
var ErrNotConfigured = errors.New("transcription not configured")

// Transcriber turns a voice note into the reply text (without prefix).
type Transcriber interface {
	Transcribe(ctx context.Context, v Voice) (string, error)
	// Configured reports whether a provider and API key are set.
	Configured() bool
	// Describe is a one-line summary for !status ("openai / model, ...").
	Describe() string
}

// Bot handles messages. Handle may be called concurrently.
type Bot struct {
	WA          Messenger
	Config      *config.Store
	Status      *status.Tracker
	Chats       *ChatTracker
	Transcripts *TranscriptStore
	Transcriber Transcriber
	// Reset unlinks WhatsApp, erases everything and restarts the process.
	Reset func(ctx context.Context) error
	Addrs func() []status.Addr
	// Network is optional: without it !status lists addresses only.
	Network Network
	// Coord is optional: without it every voice note is transcribed here.
	Coord Coord
	// Experiments is optional: set only when WAT_EXPERIMENTS=1 (M2 probe).
	Experiments *Experiment
	// WebPort is the web UI port ("" = web UI disabled).
	WebPort string
	Version string
	Started time.Time
	Now     func() time.Time
	Log     *slog.Logger

	mu           sync.Mutex
	pendingReset map[string]time.Time      // chat -> deadline
	tchatsSnap   map[string]tchatsSnapshot // self-chat -> active numbered list
	seen         map[string]struct{}
	seenOrder    []string
	warnedNoTr   bool
	cmds         []command // test override; nil uses defaultCommands
}

const maxSeen = 1000

func (b *Bot) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

func (b *Bot) log() *slog.Logger {
	if b.Log != nil {
		return b.Log
	}
	return slog.Default()
}

func (b *Bot) recent(t time.Time) bool {
	now := b.now()
	return now.Sub(t) <= RecentWindow && !t.Before(b.Started.Add(-StartMargin))
}

// firstTime records id and reports whether it was new.
func (b *Bot) firstTime(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.seen == nil {
		b.seen = make(map[string]struct{})
	}
	if _, ok := b.seen[id]; ok {
		return false
	}
	b.seen[id] = struct{}{}
	b.seenOrder = append(b.seenOrder, id)
	if len(b.seenOrder) > maxSeen {
		delete(b.seen, b.seenOrder[0])
		b.seenOrder = b.seenOrder[1:]
	}
	return true
}

// Handle processes one incoming message.
func (b *Bot) Handle(ctx context.Context, m *Message) {
	if b.Status != nil {
		b.Status.MessageSeen(m.Time)
	}
	isCoord := m.Claim != nil || m.TranscriptionOf != ""
	trimmed := strings.TrimSpace(m.Text)
	isCmd := m.FromMe && strings.HasPrefix(trimmed, "!")
	bareNum, isBareNum := 0, false
	if m.FromMe && !isCmd && trimmed != "" {
		if n, ok := parseChatIndex(trimmed); ok && b.hasActiveTChats(m.Chat) {
			bareNum, isBareNum = n, true
		}
	}
	if !isCoord && !m.IsEdit && !isCmd && !isBareNum {
		b.recordChat(ctx, m)
	}
	if !isCoord && m.Voice == nil && !isCmd && !isBareNum {
		return
	}
	if m.IsEdit || !b.recent(m.Time) {
		if isCoord {
			b.log().Info("coord: signal dropped by filter", "id", m.ID, "chat", m.Chat,
				"is_edit", m.IsEdit, "recent", b.recent(m.Time), "msg_time", m.Time, "started", b.Started)
		}
		return
	}
	if !b.firstTime(m.Chat.String() + "/" + m.ID) {
		if isCoord {
			b.log().Debug("coord: duplicate signal ignored", "id", m.ID, "chat", m.Chat)
		}
		return
	}
	// Coordination signals are not commands and never produce a reply; they
	// are fed to the coordinator and otherwise ignored.
	if b.Coord != nil {
		if m.Claim != nil {
			if !m.FromMe {
				chat := m.Chat
				if chat.IsEmpty() {
					chat = m.Claim.Chat
				}
				sender := m.Claim.Sender
				if sender.IsEmpty() {
					sender = m.Sender
				}
				if m.Claim.VoiceID == "" || sender.IsEmpty() {
					b.log().Info("coord: claim ignored (missing fields)", "id", m.ID, "chat", chat,
						"voice_id", m.Claim.VoiceID, "sender", sender)
				} else {
					b.Coord.ObserveClaim(chat, m.Claim.VoiceID, sender, m.Time)
				}
			}
			return
		}
		if m.TranscriptionOf != "" {
			if !m.FromMe {
				if m.Sender.IsEmpty() {
					b.log().Info("coord: transcription ignored (empty sender)", "id", m.ID, "chat", m.Chat,
						"voice_id", m.TranscriptionOf)
				} else {
					b.Coord.ObserveTranscription(m.Chat, m.TranscriptionOf, m.Sender)
				}
			}
			return
		}
	}
	switch {
	case m.Voice != nil:
		b.onVoice(ctx, m)
	case isCmd:
		b.onCommand(ctx, m)
	case isBareNum:
		b.onTChatsNumber(ctx, m, bareNum)
	}
}

func (b *Bot) recordChat(ctx context.Context, m *Message) {
	if b.Chats == nil || m.Chat.IsEmpty() {
		return
	}
	primary := m.Chat.ToNonAD()
	alt := m.ChatAlt.ToNonAD()
	canonical := primary

	meta, _ := b.WA.(ChatMeta)
	resolveCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	if canonical.Server == types.HiddenUserServer {
		if !alt.IsEmpty() && alt.Server == types.DefaultUserServer {
			canonical = alt
		} else if meta != nil {
			if c := meta.CanonicalChat(resolveCtx, canonical); !c.IsEmpty() {
				canonical = c.ToNonAD()
			}
		}
	}

	var altKeys []string
	for _, j := range []types.JID{primary, alt} {
		if j.IsEmpty() {
			continue
		}
		s := j.String()
		if s != canonical.String() && !slices.Contains(altKeys, s) {
			altKeys = append(altKeys, s)
		}
	}

	name := ""
	if meta != nil {
		name = strings.TrimSpace(meta.ChatName(resolveCtx, canonical))
		if name == "" && !alt.IsEmpty() && alt != canonical {
			name = strings.TrimSpace(meta.ChatName(resolveCtx, alt))
		}
		if name == "" && primary != canonical {
			name = strings.TrimSpace(meta.ChatName(resolveCtx, primary))
		}
	}
	if name == "" {
		name = strings.TrimSpace(m.ChatName)
	}

	at := m.Time
	if at.IsZero() {
		at = b.now()
	}
	b.Chats.Record(ChatEntry{
		Key:      canonical.String(),
		JID:      primary.String(),
		AltKeys:  altKeys,
		Name:     name,
		IsGroup:  m.IsGroup || canonical.Server == types.GroupServer,
		LastSeen: at,
	})
}

func (b *Bot) reply(ctx context.Context, m *Message, text string) {
	if err := b.WA.Reply(ctx, m.Chat, m.AsQuote(), text); err != nil {
		b.log().Error("reply failed", "chat", m.Chat, "err", err)
	}
}

// -- voice notes ------------------------------------------------------------

type transcriptionMeta struct {
	Chat       types.JID
	ChatAlt    types.JID
	ChatKeys   []string
	ChatName   string
	IsGroup    bool
	Sender     types.JID
	SenderJID  string
	SenderName string
	FromMe     bool
	Delivery   string
	OnDemand   bool
}

func (b *Bot) voiceMeta(m *Message, delivery string, onDemand bool) transcriptionMeta {
	return transcriptionMeta{
		Chat:       m.Chat,
		ChatAlt:    m.ChatAlt,
		ChatKeys:   m.chatKeys(),
		ChatName:   m.ChatName,
		IsGroup:    m.IsGroup || m.Chat.Server == types.GroupServer,
		Sender:     m.Sender,
		SenderJID:  m.SenderJID,
		SenderName: m.SenderName,
		FromMe:     m.FromMe,
		Delivery:   config.NormalizeDelivery(delivery),
		OnDemand:   onDemand,
	}
}

func (b *Bot) quotedVoiceMeta(m *Message, delivery string) transcriptionMeta {
	var sender types.JID
	if m.Quoted != nil {
		sender = m.Quoted.Sender
	}
	fromMe := !sender.IsEmpty() && !m.Sender.IsEmpty() && sender.ToNonAD() == m.Sender.ToNonAD()
	return transcriptionMeta{
		Chat:     m.Chat,
		ChatAlt:  m.ChatAlt,
		ChatKeys: m.chatKeys(),
		ChatName: m.ChatName,
		IsGroup:  m.IsGroup || m.Chat.Server == types.GroupServer,
		Sender:   sender,
		FromMe:   fromMe,
		Delivery: config.NormalizeDelivery(delivery),
		OnDemand: true,
	}
}

func (b *Bot) onVoice(ctx context.Context, m *Message) {
	tr := b.Config.Get().Transcription
	if !tr.Effective(m.chatKeys()...) {
		b.log().Debug("voice note: auto-transcription off", "chat", m.Chat)
		return
	}
	delivery := tr.EffectiveDelivery(m.chatKeys()...)
	meta := b.voiceMeta(m, delivery, false)
	v := Voice{
		Chat:    m.Chat,
		Quote:   m.AsQuote(),
		Audio:   m.Voice,
		FromMe:  m.FromMe,
		Seconds: int(m.Voice.GetSeconds()),
	}
	// Multi-transcriber coordination only applies to public replies in the
	// shared chat; private/local deliveries never post there.
	if b.Coord != nil && delivery == config.DeliveryChat {
		var lease Lease
		lease = b.Coord.Acquire(ctx, v)
		if lease == nil {
			// Another instance claims this note (or already posted it).
			return
		}
		b.transcribeLeased(ctx, meta, v, lease)
		return
	}
	b.transcribe(ctx, meta, v, nil)
}

// transcribeLeased transcribes and delivers only if the lease survived.
func (b *Bot) transcribeLeased(ctx context.Context, meta transcriptionMeta, v Voice, lease Lease) {
	text, err := b.transcribeText(ctx, v)
	if err != nil {
		b.logTranscribeError(meta.Chat, v.Quote.ID, err)
		return
	}
	if !lease.StillMine() {
		b.log().Info("coord: result dropped, a peer won", "chat", meta.Chat, "msg", v.Quote.ID)
		return
	}
	b.postTranscription(ctx, meta, v, text)
}

// transcribe runs the transcriber and delivers the result according to the
// chat's effective delivery mode. When cmd is not nil (the !t command),
// transcription problems are reported to it.
func (b *Bot) transcribe(ctx context.Context, meta transcriptionMeta, v Voice, cmd *Message) {
	text, err := b.transcribeText(ctx, v)
	if err == nil {
		b.postTranscription(ctx, meta, v, text)
		return
	}
	if cmd != nil {
		b.reportTranscribeError(ctx, cmd, err)
		return
	}
	b.logTranscribeError(meta.Chat, v.Quote.ID, err)
}

func (b *Bot) logTranscribeError(chat types.JID, msgID string, err error) {
	if errors.Is(err, ErrNotConfigured) {
		b.mu.Lock()
		warn := !b.warnedNoTr
		b.warnedNoTr = true
		b.mu.Unlock()
		if warn {
			b.log().Warn("transcription not configured: voice notes are ignored")
		}
		return
	}
	b.log().Error("transcription failed", "chat", chat, "msg", msgID, "err", err)
}

// transcribeText runs the provider call plus the "no speech" normalisation.
func (b *Bot) transcribeText(ctx context.Context, v Voice) (string, error) {
	var text string
	err := ErrNotConfigured
	if b.Transcriber != nil && b.Transcriber.Configured() {
		text, err = b.Transcriber.Transcribe(ctx, v)
	}
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(text) == "" {
		text = b.t(msgNoSpeech)
	}
	return text, nil
}

// reportTranscribeError tells the user (only for !t) why nothing was posted.
func (b *Bot) reportTranscribeError(ctx context.Context, cmd *Message, err error) {
	if errors.Is(err, ErrNotConfigured) {
		b.mu.Lock()
		warn := !b.warnedNoTr
		b.warnedNoTr = true
		b.mu.Unlock()
		if warn {
			b.log().Warn("transcription not configured: voice notes are ignored")
		}
		b.reply(ctx, cmd, b.t(msgTranscriptionNotConfigured))
		return
	}
	b.log().Error("transcription failed", "chat", cmd.Chat, "msg", cmd.Quoted.ID, "err", err)
	b.reply(ctx, cmd, b.t(msgTranscriptionFailed))
}

// postTranscription records the transcription and delivers it according to
// meta.Delivery (original chat, private self-chat, or web UI local only).
func (b *Bot) postTranscription(ctx context.Context, meta transcriptionMeta, v Voice, text string) {
	delivery := config.NormalizeDelivery(meta.Delivery)
	chatKey, chatName, senderJID, senderName := b.resolveTranscriptContext(ctx, meta)
	now := b.now()

	if b.Transcripts != nil {
		b.Transcripts.Add(TranscriptEntry{
			Timestamp:  now,
			ChatKey:    chatKey,
			ChatName:   chatName,
			SenderName: senderName,
			SenderJID:  senderJID,
			Text:       text,
			Delivery:   delivery,
			OnDemand:   meta.OnDemand,
		})
	}

	switch delivery {
	case config.DeliveryLocal:
		b.log().Debug("transcription stored locally", "chat", meta.Chat)
		if b.Status != nil {
			b.Status.Transcribed(now)
		}
	case config.DeliverySelf:
		if b.WA.IsSelfChat(ctx, meta.Chat) {
			if err := b.WA.ReplyTagged(ctx, meta.Chat, v.Quote, TranscriptionPrefix+text); err != nil {
				b.log().Error("posting transcription failed", "chat", meta.Chat, "err", err)
				return
			}
			if b.Status != nil {
				b.Status.Transcribed(now)
			}
			return
		}
		sm, ok := b.WA.(SelfMessenger)
		if !ok {
			b.log().Error("self-chat delivery unavailable: messenger does not support SendSelf", "chat", meta.Chat)
			return
		}
		formatted := b.formatSelfDelivery(meta, chatKey, chatName, senderJID, senderName, text)
		if err := sm.SendSelf(ctx, formatted); err != nil {
			b.log().Error("sending transcription to self-chat failed", "chat", meta.Chat, "err", err)
			return
		}
		if b.Status != nil {
			b.Status.Transcribed(now)
		}
	default:
		if err := b.WA.ReplyTagged(ctx, meta.Chat, v.Quote, TranscriptionPrefix+text); err != nil {
			b.log().Error("posting transcription failed", "chat", meta.Chat, "err", err)
			return
		}
		if b.Status != nil {
			b.Status.Transcribed(now)
		}
	}
}

func (b *Bot) resolveTranscriptContext(ctx context.Context, meta transcriptionMeta) (chatKey, chatName, senderJID, senderName string) {
	cm, _ := b.WA.(ChatMeta)
	resolveCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	if b.Chats != nil {
		if entry, ok := b.Chats.Get(meta.ChatKeys...); ok {
			chatKey = entry.Key
			chatName = entry.Name
		}
	}

	primary := meta.Chat.ToNonAD()
	alt := meta.ChatAlt.ToNonAD()
	if chatKey == "" && !primary.IsEmpty() {
		canon := primary
		if canon.Server == types.HiddenUserServer {
			if !alt.IsEmpty() && alt.Server == types.DefaultUserServer {
				canon = alt
			} else if cm != nil {
				if c := cm.CanonicalChat(resolveCtx, canon); !c.IsEmpty() {
					canon = c.ToNonAD()
				}
			}
		}
		chatKey = canon.String()
	}

	if chatName == "" && cm != nil {
		if jid, err := types.ParseJID(chatKey); err == nil && !jid.IsEmpty() {
			chatName = strings.TrimSpace(cm.ChatName(resolveCtx, jid))
		}
		if chatName == "" && !alt.IsEmpty() {
			chatName = strings.TrimSpace(cm.ChatName(resolveCtx, alt))
		}
		if chatName == "" && !primary.IsEmpty() {
			chatName = strings.TrimSpace(cm.ChatName(resolveCtx, primary))
		}
	}
	if chatName == "" {
		chatName = strings.TrimSpace(meta.ChatName)
	}

	senderJID = strings.TrimSpace(meta.SenderJID)
	if senderJID == "" && !meta.Sender.IsEmpty() {
		sj := meta.Sender.ToNonAD()
		if sj.Server == types.HiddenUserServer && cm != nil {
			if c := cm.CanonicalChat(resolveCtx, sj); !c.IsEmpty() {
				sj = c.ToNonAD()
			}
		}
		senderJID = sj.String()
	}

	senderName = strings.TrimSpace(meta.SenderName)
	if senderName == "" && cm != nil {
		if sj, err := types.ParseJID(senderJID); err == nil && !sj.IsEmpty() {
			senderName = strings.TrimSpace(cm.ChatName(resolveCtx, sj))
		}
		if senderName == "" && !meta.Sender.IsEmpty() {
			senderName = strings.TrimSpace(cm.ChatName(resolveCtx, meta.Sender.ToNonAD()))
		}
	}
	if senderName == "" && b.Chats != nil {
		var lookup []string
		if senderJID != "" {
			lookup = append(lookup, senderJID)
		}
		if !meta.Sender.IsEmpty() {
			lookup = append(lookup, meta.Sender.ToNonAD().String())
		}
		if len(lookup) > 0 {
			senderName = strings.TrimSpace(b.Chats.NameFor(lookup...))
		}
	}
	if senderName == "" && !meta.IsGroup && !meta.FromMe && chatName != "" {
		senderName = chatName
	}

	return chatKey, chatName, senderJID, senderName
}

func (b *Bot) formatSelfDelivery(meta transcriptionMeta, chatKey, chatName, senderJID, senderName, text string) string {
	chatDisplay := strings.TrimSpace(chatName)
	if chatDisplay == "" {
		chatDisplay = formatJIDDisplay(chatKey)
	}
	senderDisplay := strings.TrimSpace(senderName)
	if senderDisplay == "" && meta.IsGroup && senderJID != "" {
		senderDisplay = formatJIDDisplay(senderJID)
	}
	if senderDisplay != "" && senderDisplay != chatDisplay {
		return b.t(msgDeliverySelfFromIn, senderDisplay, chatDisplay, text)
	}
	return b.t(msgDeliverySelfFrom, chatDisplay, text)
}

// -- commands ---------------------------------------------------------------

func lower(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = strings.ToLower(a)
	}
	return out
}

func (b *Bot) cmdTranscription(ctx context.Context, m *Message, rawArgs []string) {
	args := lower(rawArgs)
	if len(args) == 0 && m.Quoted != nil && m.Quoted.Voice != nil {
		b.recordChat(ctx, m)
		delivery := b.Config.Get().Transcription.EffectiveDelivery(m.chatKeys()...)
		b.transcribe(ctx, b.quotedVoiceMeta(m, delivery), Voice{Chat: m.Chat, Quote: m.Quoted.Quote, Audio: m.Quoted.Voice}, m)
		return
	}
	switch {
	case len(args) == 0:
		b.recordChat(ctx, m)
		tr := b.Config.Get().Transcription
		chat := b.t(msgNotSet)
		if v, ok := tr.Override(m.chatKeys()...); ok {
			chat = b.onoff(v)
		}
		b.reply(ctx, m, b.t(msgTranscriptionState,
			b.onoff(tr.Global), chat, b.onoff(tr.Effective(m.chatKeys()...)),
			b.t(msgTranscriptionUsage)))
	case len(args) == 1 && (args[0] == "on" || args[0] == "off"):
		b.recordChat(ctx, m)
		on := args[0] == "on"
		err := b.Config.Update(func(c *config.Config) {
			if c.Transcription.Chats == nil {
				c.Transcription.Chats = map[string]bool{}
			}
			for _, k := range m.chatKeys() {
				c.Transcription.Chats[k] = on
			}
		})
		saved := msgAutoOffChat
		if on {
			saved = msgAutoOnChat
		}
		b.replySaved(ctx, m, err, b.t(saved))
	case len(args) == 2 && args[0] == "global" && (args[1] == "on" || args[1] == "off"):
		on := args[1] == "on"
		err := b.Config.Update(func(c *config.Config) { c.Transcription.Global = on })
		saved := msgAutoOffGlobal
		if on {
			saved = msgAutoOnGlobal
		}
		b.replySaved(ctx, m, err, b.t(saved))
	default:
		b.reply(ctx, m, b.t(msgInvalidArgs, b.t(msgTranscriptionUsage)))
	}
}

func (b *Bot) replySaved(ctx context.Context, m *Message, err error, ok string) {
	if err != nil {
		b.log().Error("saving config failed", "err", err)
		b.reply(ctx, m, b.t(msgSaveFailed))
		return
	}
	b.reply(ctx, m, ok)
}

func (b *Bot) cmdReset(ctx context.Context, m *Message, rawArgs []string) {
	args := lower(rawArgs)
	key := m.Chat.String()
	now := b.now()
	if len(args) == 0 {
		b.mu.Lock()
		if b.pendingReset == nil {
			b.pendingReset = map[string]time.Time{}
		}
		b.pendingReset[key] = now.Add(ResetConfirmWindow)
		b.mu.Unlock()
		b.reply(ctx, m, b.t(msgResetPrompt))
		return
	}
	if len(args) != 1 || args[0] != "confirm" {
		b.reply(ctx, m, b.t(msgResetUsage))
		return
	}
	b.mu.Lock()
	deadline, ok := b.pendingReset[key]
	delete(b.pendingReset, key)
	b.mu.Unlock()
	if !ok || now.After(deadline) {
		b.reply(ctx, m, b.t(msgResetNothing))
		return
	}
	b.reply(ctx, m, b.t(msgResetDone))
	b.log().Warn("reset requested from WhatsApp")
	if b.Reset == nil {
		return
	}
	if err := b.Reset(ctx); err != nil {
		b.log().Error("reset failed", "err", err)
	}
}

func (b *Bot) cmdPassword(ctx context.Context, m *Message, args []string) {
	var pw string
	generated := false
	switch len(args) {
	case 0:
		pw = RandomPassword()
		generated = true
	case 1:
		pw = args[0]
		if len([]rune(pw)) < MinPasswordLen {
			b.reply(ctx, m, b.t(msgPasswordTooShort, MinPasswordLen))
			b.deleteCommand(ctx, m)
			return
		}
	default:
		b.reply(ctx, m, b.t(msgPasswordUsage))
		b.deleteCommand(ctx, m)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err == nil {
		err = b.Config.Update(func(c *config.Config) { c.Web.PasswordHash = string(hash) })
	}
	if err != nil {
		b.log().Error("setting the web password failed", "err", err)
		b.reply(ctx, m, b.t(msgPasswordSaveFailed))
		return
	}
	if generated {
		b.reply(ctx, m, b.t(msgPasswordGenerated, pw))
		return
	}
	// The command carries the password in clear: remove it from the history.
	// Reply first, while the quoted message still exists.
	b.reply(ctx, m, b.t(msgPasswordUpdated))
	b.deleteCommand(ctx, m)
}

func (b *Bot) deleteCommand(ctx context.Context, m *Message) {
	if err := b.WA.Delete(ctx, m.Chat, m.ID); err != nil {
		b.log().Error("deleting the command message failed", "err", err)
	}
}

// RandomPassword returns 12 characters without look-alikes (0/O, 1/l/I).
func RandomPassword() string {
	const alphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	return randomFrom(alphabet, 12)
}

// randomFrom draws n characters uniformly (rejection sampling, no modulo bias).
func randomFrom(alphabet string, n int) string {
	limit := 256 - 256%len(alphabet)
	out := make([]byte, 0, n)
	var buf [32]byte
	for len(out) < n {
		_, _ = rand.Read(buf[:])
		for _, c := range buf {
			if int(c) < limit && len(out) < n {
				out = append(out, alphabet[int(c)%len(alphabet)])
			}
		}
	}
	return string(out)
}
