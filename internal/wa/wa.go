// Package wa is the WhatsApp connection: a whatsmeow companion device whose
// session lives in a pure-Go SQLite file. It translates whatsmeow events into
// bot.Message values and implements bot.Messenger.
package wa

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mdp/qrterminal/v3"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/emdioh/wa-transcriber/internal/bot"
	"github.com/emdioh/wa-transcriber/internal/status"
)

// DeviceName is the tool's own name, used in logs, the web UI and !status.
// It is deliberately *not* what the phone shows: see init below, the linked
// device presents itself as a WhatsApp Web session in Chrome on Ubuntu.
const DeviceName = "WA Transcriber"

// deviceOS is the operating system a WhatsApp Web session in Chrome reports.
// The phone renders "<browser> (<os>)" in Linked devices, so this shows up as
// "Chrome (Ubuntu)".
const deviceOS = "Ubuntu"

// Options configures Open.
type Options struct {
	DBPath string
	Log    *slog.Logger
	Status *status.Tracker
	// QROut receives a terminal rendering of pairing QR codes (nil: none).
	QROut io.Writer
	// ConsoleOut receives pairing QR codes and URLs on an additional console
	// such as HDMI /dev/tty1 (nil: none).
	ConsoleOut io.Writer
	// DisplayURLs returns the device's current web UI URLs (such as
	// http://wa.local/ and http://<ip>/) to print alongside every pairing QR
	// code refresh (nil: none).
	DisplayURLs func() []string
	// Experiments enables M2 experiment probe sending and probe-rx logging (WAT_EXPERIMENTS=1).
	Experiments bool
}

// Client wraps a whatsmeow client.
type Client struct {
	opts      Options
	container *sqlstore.Container
	cli       *whatsmeow.Client
	log       *slog.Logger

	// OnMessage is called (in its own goroutine) for every incoming message.
	OnMessage func(*bot.Message)
	// OnLoggedOut is called when the phone unlinks this device.
	OnLoggedOut func()

	groupMu    sync.Mutex
	groupCache map[types.JID]groupEntry

	pairMu       sync.Mutex
	pairPhone    string // pair with a code for this number instead of the QR
	pairCodeSent bool   // a code is on screen for the current attempt
	pairReady    bool   // connected and waiting to be paired
	qr           qrChanCache
}

type groupEntry struct {
	selfOnly bool
	name     string
	expires  time.Time
}

const groupCacheTTL = 2 * time.Minute

func init() {
	// Present as a plain WhatsApp Web session: the phone's "Linked devices"
	// list shows "Chrome (Ubuntu)" instead of a strange desktop client, and
	// the pair-code request takes its type from PlatformType as well. The
	// app version comes from the library (store.GetWAVersion), so it moves
	// with the library instead of looking like a client from 2015.
	//
	// These props travel with the pairing handshake only: an already linked
	// device keeps the identity it registered with until it is paired again.
	store.SetOSInfo(deviceOS, store.GetWAVersion())
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_CHROME.Enum()
	// Only new messages matter: ask the phone for as little history as possible.
	store.DeviceProps.RequireFullSync = proto.Bool(false)
	if h := store.DeviceProps.HistorySyncConfig; h != nil {
		h.FullSyncDaysLimit = proto.Uint32(1)
		h.RecentSyncDaysLimit = proto.Uint32(1)
		h.InitialSyncMaxMessagesPerChat = proto.Uint32(1)
	}
}

// Open opens (or creates) the session database.
func Open(ctx context.Context, opts Options) (*Client, error) {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	dsn := "file:" + opts.DBPath +
		"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	container, err := sqlstore.New(ctx, "sqlite", dsn, newLogger(log.With("module", "db"), slog.LevelWarn))
	if err != nil {
		return nil, fmt.Errorf("open session db: %w", err)
	}
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		container.Close()
		return nil, fmt.Errorf("load device: %w", err)
	}
	c := &Client{
		opts:       opts,
		container:  container,
		log:        log,
		groupCache: map[types.JID]groupEntry{},
	}
	c.cli = whatsmeow.NewClient(device, newLogger(log.With("module", "whatsmeow"), slog.LevelInfo))
	c.cli.EnableAutoReconnect = true
	c.cli.ManualHistorySyncDownload = true // never download history blobs
	c.cli.AddEventHandler(c.onEvent)
	return c, nil
}

// Paired reports whether the device is linked to an account.
func (c *Client) Paired() bool { return c.cli.Store.ID != nil }

// Run connects, pairing first if needed (QR codes, or a pairing code when
// pairPhone is set), and returns once connected. Pairing attempts repeat
// until ctx ends: a headless device must never give up.
func (c *Client) Run(ctx context.Context, pairPhone string) error {
	c.pairMu.Lock()
	c.pairPhone = pairPhone
	c.pairMu.Unlock()
	for !c.Paired() {
		if err := c.pairOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			c.log.Warn("pairing attempt ended", "err", err)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Second):
			}
		}
	}
	if c.cli.IsConnected() {
		return nil
	}
	return c.cli.ConnectContext(ctx)
}

var errPairTimeout = errors.New("pairing codes expired")

// ErrNotReady: the pairing connection is not up yet (or already paired).
var ErrNotReady = errors.New("WhatsApp is not waiting for pairing right now, try again in a few seconds")

// pairOnce runs one connect attempt on the pairing QR channel, creating the
// channel only once for the whole pairing session.
//
// whatsmeow registers an event handler per GetQRChannel call and removes it
// only when that channel closes. A connect attempt that fails after
// GetQRChannel (no network yet, DNS down, WhatsApp unreachable) therefore
// leaves its handler behind with an already cancelled context. That handler
// still receives the next attempt's QR code event and then takes the
// context-done branch of its emitter, which calls client.Disconnect(): the
// socket dies milliseconds after the QR is shown, the phone scans a code that
// is already dead and reports "cannot pair", and because the disconnect is
// expected it emits no event and no reconnect. Reusing one channel for every
// attempt keeps exactly one live handler.
func (c *Client) pairOnce(ctx context.Context) error {
	ch, err := c.qrChannel(ctx)
	if err != nil {
		return err
	}
	if err := c.cli.ConnectContext(ctx); err != nil {
		// Keep the channel for the next attempt: it has not seen an event
		// yet, and asking for a second one would leave this attempt's
		// handler behind (see the comment above) to kill the socket.
		return err
	}
	// From here on the channel has been used, so the next attempt needs a
	// fresh one (whatsmeow removes its handler when it closes it).
	defer c.dropQRChannel()
	c.pairMu.Lock()
	c.pairCodeSent = false
	phone := c.pairPhone
	c.pairMu.Unlock()
	defer func() {
		c.pairMu.Lock()
		c.pairReady = false
		c.pairMu.Unlock()
		c.setPairing("")
	}()
	return c.consumeQRChannel(ctx, ch, phone)
}

func (c *Client) consumeQRChannel(ctx context.Context, ch <-chan whatsmeow.QRChannelItem, phone string) error {
	log := c.log
	if log == nil {
		log = slog.Default()
	}
	first := true
	for item := range ch {
		switch item.Event {
		case whatsmeow.QRChannelEventCode:
			if first {
				first = false
				c.pairMu.Lock()
				c.pairReady = true
				c.pairMu.Unlock()
				if phone != "" {
					if err := c.requestCode(ctx, phone); err != nil {
						log.Error("pairing code request failed", "err", err)
					}
				}
			}
			c.pairMu.Lock()
			codeOnScreen := c.pairCodeSent
			c.pairMu.Unlock()
			if !codeOnScreen {
				c.setPairing("qr:" + item.Code)
				log.Info("scan the QR code: WhatsApp → Linked devices → Link a device", "expires_in", item.Timeout)
				c.printPairingQR(item.Code)
			}
		case whatsmeow.QRChannelSuccess.Event:
			var jid any
			if c.cli != nil && c.cli.Store != nil {
				jid = c.cli.Store.ID
			}
			log.Info("paired", "jid", jid)
			return nil
		case whatsmeow.QRChannelTimeout.Event:
			return errPairTimeout
		case whatsmeow.QRChannelEventError:
			return fmt.Errorf("pairing error: %w", item.Error)
		default:
			log.Info("pairing event", "event", item.Event)
		}
	}
	if c.cli != nil && c.Paired() {
		return nil
	}
	return errors.New("pairing channel closed")
}

// printPairingQR renders code together with the device's current web UI URLs
// into a single buffer and writes it atomically to QROut and ConsoleOut so the
// URLs are reprinted on every QR refresh and never scroll off screen while
// unpaired.
func (c *Client) printPairingQR(code string) {
	if c.opts.QROut == nil && c.opts.ConsoleOut == nil {
		return
	}
	var buf bytes.Buffer
	buf.WriteByte('\n')
	qrterminal.GenerateHalfBlock(code, qrterminal.L, &buf)
	if c.opts.DisplayURLs != nil {
		writePairingURLs(&buf, c.opts.DisplayURLs())
	}
	payload := buf.Bytes()
	if c.opts.QROut != nil {
		_, _ = c.opts.QROut.Write(payload)
	}
	if c.opts.ConsoleOut != nil {
		_, _ = c.opts.ConsoleOut.Write(payload)
	}
}

func writePairingURLs(w io.Writer, urls []string) {
	var valid []string
	for _, u := range urls {
		if u = strings.TrimSpace(u); u != "" {
			valid = append(valid, u)
		}
	}
	if len(valid) == 0 {
		return
	}
	fmt.Fprintln(w, "----------------------------------------")
	fmt.Fprintln(w, "WA Transcriber Web UI:")
	for _, u := range valid {
		fmt.Fprintf(w, "  %s\n", u)
	}
	fmt.Fprintln(w, "----------------------------------------")
}

// qrChanCache keeps the pairing QR channel across connect attempts.
type qrChanCache struct {
	mu     sync.Mutex
	ch     <-chan whatsmeow.QRChannelItem
	cancel context.CancelFunc
}

// get returns the cached channel, or creates one with mk. The maker is called
// at most once while a channel is open.
func (q *qrChanCache) get(ctx context.Context, mk func(context.Context) (<-chan whatsmeow.QRChannelItem, error)) (<-chan whatsmeow.QRChannelItem, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.ch != nil {
		return q.ch, nil
	}
	qrCtx, cancel := context.WithCancel(ctx)
	ch, err := mk(qrCtx)
	if err != nil {
		cancel()
		return nil, err
	}
	q.ch, q.cancel = ch, cancel
	return ch, nil
}

// drop forgets a channel that whatsmeow has closed and releases its context.
func (q *qrChanCache) drop() {
	q.mu.Lock()
	cancel := q.cancel
	q.ch, q.cancel = nil, nil
	q.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// qrChannel returns the pairing QR channel, creating it on first use and
// reusing it across connect attempts. See pairOnce for why the channel must
// not be recreated after a failed attempt.
func (c *Client) qrChannel(ctx context.Context) (<-chan whatsmeow.QRChannelItem, error) {
	return c.qr.get(ctx, c.cli.GetQRChannel)
}

// dropQRChannel forgets the QR channel after it has been used up.
func (c *Client) dropQRChannel() {
	c.qr.drop()
}

func (c *Client) requestCode(ctx context.Context, phone string) error {
	code, err := c.cli.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
	if err != nil {
		return err
	}
	c.pairMu.Lock()
	c.pairCodeSent = true
	c.pairMu.Unlock()
	c.log.Info("pairing code: on the phone open Linked devices → Link with phone number", "code", code)
	c.setPairing("code:" + code)
	return nil
}

// RequestPairingCode switches pairing to "link with phone number" for phone
// (with country code). Later attempts keep using it until UseQR is called.
func (c *Client) RequestPairingCode(ctx context.Context, phone string) error {
	c.pairMu.Lock()
	ready := c.pairReady && !c.Paired()
	if ready {
		c.pairPhone = phone
	}
	c.pairMu.Unlock()
	if !ready {
		return ErrNotReady
	}
	return c.requestCode(ctx, phone)
}

// UseQR goes back to QR pairing (from the next QR code on).
func (c *Client) UseQR() {
	c.pairMu.Lock()
	c.pairPhone = ""
	c.pairCodeSent = false
	c.pairMu.Unlock()
}

func (c *Client) setPairing(code string) {
	if c.opts.Status != nil {
		c.opts.Status.SetPairingCode(code)
	}
}

// Close disconnects and closes the database.
func (c *Client) Close() {
	c.dropQRChannel()
	c.cli.Disconnect()
	if err := c.container.Close(); err != nil {
		c.log.Warn("closing session db", "err", err)
	}
}

// Logout unlinks the device (best effort) and removes the session files.
func (c *Client) Logout(ctx context.Context) {
	if c.Paired() {
		if err := c.cli.Logout(ctx); err != nil {
			c.log.Warn("logout failed, deleting the session locally", "err", err)
		}
	}
	c.Close()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(c.opts.DBPath + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			c.log.Warn("removing session file", "file", c.opts.DBPath+suffix, "err", err)
		}
	}
}

// -- events -----------------------------------------------------------------

func (c *Client) onEvent(evt any) {
	st := c.opts.Status
	switch v := evt.(type) {
	case *events.Message:
		m := c.convert(v)
		if m == nil || c.OnMessage == nil {
			return
		}
		go c.OnMessage(m)
	case *events.Connected:
		c.log.Info("connected to WhatsApp")
		if st != nil {
			st.SetConnected(true)
			if id := c.cli.Store.ID; id != nil {
				st.SetAccount(id.User)
			}
		}
	case *events.Disconnected:
		c.log.Warn("disconnected from WhatsApp")
		if st != nil {
			st.SetConnected(false)
		}
	case *events.LoggedOut:
		c.log.Warn("logged out by the phone", "reason", v.Reason)
		if st != nil {
			st.SetConnected(false)
			st.SetAccount("")
		}
		if c.OnLoggedOut != nil {
			go c.OnLoggedOut()
		}
	case *events.StreamReplaced:
		c.log.Error("another client with this session connected: stream replaced")
	case *events.TemporaryBan:
		c.log.Error("temporary ban", "ban", v.String())
	case *events.HistorySync:
		// Ignored on purpose (ManualHistorySyncDownload): nothing is downloaded.
	}
}

// convert hooks M2 experiment logging (when enabled) before converting v,
// resolves LID senders to phone-number JIDs when known, and enriches
// SenderName from the local contacts store when available.
func (c *Client) convert(v *events.Message) *bot.Message {
	if c.opts.Experiments {
		c.logProbeRx(v)
	}
	m := convert(v)
	if m == nil || c.cli == nil || c.cli.Store == nil {
		return m
	}
	ctx := context.Background()
	if m.Claim != nil && m.Claim.Sender.Server == types.HiddenUserServer && c.cli.Store.LIDs != nil {
		m.Claim.Sender = c.CanonicalChat(ctx, m.Claim.Sender)
	}
	senderJID := m.Sender.ToNonAD()
	if m.SenderJID != "" {
		if parsed, err := types.ParseJID(m.SenderJID); err == nil && !parsed.IsEmpty() {
			senderJID = parsed.ToNonAD()
		}
	}
	if senderJID.Server == types.HiddenUserServer && c.cli.Store.LIDs != nil {
		if canon := c.CanonicalChat(ctx, senderJID); !canon.IsEmpty() {
			senderJID = canon.ToNonAD()
			m.SenderJID = senderJID.String()
		}
	}
	if c.cli.Store.Contacts != nil && !senderJID.IsEmpty() {
		name := strings.TrimSpace(c.ChatName(ctx, senderJID))
		if name == "" && !m.Sender.IsEmpty() && m.Sender.ToNonAD() != senderJID {
			name = strings.TrimSpace(c.ChatName(ctx, m.Sender.ToNonAD()))
		}
		if name != "" {
			m.SenderName = name
		}
	}
	return m
}

// convert extracts the fields the bot needs; nil for messages to ignore.
func convert(v *events.Message) *bot.Message {
	info := v.Info
	if info.Chat.Server == types.BroadcastServer || info.Chat.Server == types.NewsletterServer {
		return nil // status updates, broadcast lists, channels
	}
	msg := v.Message
	if msg == nil {
		return nil
	}
	sender := info.Sender.ToNonAD()
	if sender.Server != types.DefaultUserServer && info.SenderAlt.Server == types.DefaultUserServer {
		sender = info.SenderAlt.ToNonAD()
	}
	m := &bot.Message{
		Chat:       info.Chat,
		Sender:     info.Sender,
		SenderName: strings.TrimSpace(info.PushName),
		ID:         info.ID,
		FromMe:     info.IsFromMe,
		IsGroup:    info.IsGroup,
		IsEdit:     v.IsEdit,
		Time:       info.Timestamp,
		Raw:        msg,
	}
	if !sender.IsEmpty() {
		m.SenderJID = sender.String()
	}
	if !info.IsGroup {
		if info.IsFromMe {
			m.ChatAlt = info.RecipientAlt
		} else {
			m.ChatAlt = info.SenderAlt
			m.ChatName = info.PushName
		}
	}
	switch {
	case msg.GetConversation() != "":
		m.Text = msg.GetConversation()
	case msg.GetExtendedTextMessage() != nil:
		ext := msg.GetExtendedTextMessage()
		m.Text = ext.GetText()
		m.Quoted = quoted(info, ext.GetContextInfo())
		m.TranscriptionOf = transcriptionOf(ext)
	}
	// A claim is an empty reaction carrying our grouping key: invisible in
	// every official client (no reaction is sent, one is removed).
	if r := msg.GetReactionMessage(); r != nil && r.GetGroupingKey() == ClaimGroupingKey {
		sender := info.Sender.ToNonAD()
		if sender.Server != types.DefaultUserServer && info.SenderAlt.Server == types.DefaultUserServer {
			sender = info.SenderAlt.ToNonAD()
		}
		m.Claim = &bot.ClaimInfo{
			VoiceID: r.GetKey().GetID(),
			Chat:    chatOfKey(r.GetKey()),
			Sender:  sender,
		}
	}
	if a := msg.GetAudioMessage(); isVoice(a) {
		m.Voice = a
	}
	// A bare SenderKeyDistributionMessage (<enc type="msg">) is dispatched by
	// whatsmeow alongside the real group payload (<enc type="skmsg">) with the
	// same message ID; ignore it so it never interferes with the real event.
	if msg.GetSenderKeyDistributionMessage() != nil &&
		m.Voice == nil && m.Claim == nil && m.TranscriptionOf == "" && m.Text == "" {
		return nil
	}
	return m
}

// Wire format for multi-transcriber coordination (see docs/ARCHITECTURE.md §6).
const (
	// ClaimGroupingKey marks an empty reaction as "I am transcribing this".
	ClaimGroupingKey = "wat/claim/1"
	// TagSource is set in ContextInfo.ConversionSource of a transcription
	// reply, so peers can recognise it without visible markers.
	TagSource = "wat/1"
	// LegacyPrefix is how Megachat transcriptions start; recognised so a
	// second instance does not duplicate them.
	LegacyPrefix = "🎤 Trascrizione:"
)

// transcriptionOf reports the voice note a tagged reply belongs to.
func transcriptionOf(ext *waE2E.ExtendedTextMessage) string {
	ci := ext.GetContextInfo()
	if ci.GetStanzaID() == "" {
		return ""
	}
	if ci.GetConversionSource() == TagSource ||
		strings.HasPrefix(strings.TrimSpace(ext.GetText()), LegacyPrefix) {
		return ci.GetStanzaID()
	}
	return ""
}

func chatOfKey(k *waCommon.MessageKey) types.JID {
	if k == nil || k.GetRemoteJID() == "" {
		return types.EmptyJID
	}
	jid, err := types.ParseJID(k.GetRemoteJID())
	if err != nil {
		return types.EmptyJID
	}
	return jid
}

func quoted(info types.MessageInfo, ci *waE2E.ContextInfo) *bot.QuotedMessage {
	if ci.GetStanzaID() == "" {
		return nil
	}
	q := &bot.QuotedMessage{Quote: bot.Quote{ID: ci.GetStanzaID(), Raw: ci.GetQuotedMessage()}}
	if p := ci.GetParticipant(); p != "" {
		if jid, err := types.ParseJID(p); err == nil {
			q.Sender = jid
		}
	}
	if q.Sender.IsEmpty() && !info.IsGroup {
		q.Sender = info.Chat
	}
	if a := ci.GetQuotedMessage().GetAudioMessage(); isVoice(a) {
		q.Voice = a
	}
	return q
}

// isVoice: push-to-talk notes, or Ogg/Opus audio whose PTT flag got lost.
func isVoice(a *waE2E.AudioMessage) bool {
	if a == nil {
		return false
	}
	if a.GetPTT() {
		return true
	}
	mime := strings.ToLower(strings.TrimSpace(strings.SplitN(a.GetMimetype(), ";", 2)[0]))
	return mime == "audio/ogg" || mime == "audio/opus"
}

// DownloadAudio fetches and decrypts a voice note (transcribe.Downloader).
func (c *Client) DownloadAudio(ctx context.Context, a *waE2E.AudioMessage) ([]byte, error) {
	return c.cli.Download(ctx, a)
}

// -- bot.Messenger ----------------------------------------------------------

var (
	_ bot.Messenger     = (*Client)(nil)
	_ bot.ChatMeta      = (*Client)(nil)
	_ bot.SelfMessenger = (*Client)(nil)
)

// SendSelf sends a plain text message to the owner's "Message yourself" chat.
func (c *Client) SendSelf(ctx context.Context, text string) error {
	if c.cli == nil || c.cli.Store == nil || c.cli.Store.ID == nil {
		return errors.New("self-chat unavailable: device is not paired")
	}
	selfJID := c.cli.Store.ID.ToNonAD()
	_, err := c.cli.SendMessage(ctx, selfJID, &waE2E.Message{
		Conversation: proto.String(text),
	})
	return err
}

// Reply posts text in chat quoting q.
func (c *Client) Reply(ctx context.Context, chat types.JID, q bot.Quote, text string) error {
	ci := &waE2E.ContextInfo{StanzaID: proto.String(q.ID), QuotedMessage: q.Raw}
	if !q.Sender.IsEmpty() {
		ci.Participant = proto.String(q.Sender.ToNonAD().String())
	}
	_, err := c.cli.SendMessage(ctx, chat, &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(text), ContextInfo: ci},
	})
	return err
}

// ReplyTagged is Reply with the coordination tag in ContextInfo, so peer
// instances recognise the transcription as such (invisible in the clients).
func (c *Client) ReplyTagged(ctx context.Context, chat types.JID, q bot.Quote, text string) error {
	ci := &waE2E.ContextInfo{
		StanzaID:         proto.String(q.ID),
		QuotedMessage:    q.Raw,
		ConversionSource: proto.String(TagSource),
	}
	if !q.Sender.IsEmpty() {
		ci.Participant = proto.String(q.Sender.ToNonAD().String())
	}
	_, err := c.cli.SendMessage(ctx, chat, &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(text), ContextInfo: ci},
	})
	return err
}

// Claim publishes "I am transcribing voiceID" as an empty reaction with a
// grouping key: no reaction is added, so nothing is visible in the chat.
func (c *Client) Claim(ctx context.Context, chat, voiceSender types.JID, voiceID string) error {
	msg := c.cli.BuildReaction(chat, voiceSender, voiceID, "")
	if r := msg.GetReactionMessage(); r != nil {
		r.GroupingKey = proto.String(ClaimGroupingKey)
	}
	_, err := c.cli.SendMessage(ctx, chat, msg)
	return err
}

// Self returns our own JIDs (phone-number and LID form), for coordination.
func (c *Client) Self() []types.JID {
	var out []types.JID
	if id := c.cli.Store.ID; id != nil {
		out = append(out, id.ToNonAD())
	}
	if lid := c.cli.Store.LID; !lid.IsEmpty() {
		out = append(out, lid.ToNonAD())
	}
	return out
}

// Delete revokes one of the owner's messages for everyone.
func (c *Client) Delete(ctx context.Context, chat types.JID, id string) error {
	_, err := c.cli.SendMessage(ctx, chat, c.cli.BuildRevoke(chat, types.EmptyJID, id))
	return err
}

// CanonicalChat returns the phone-number form of a LID chat when known, so
// the two keys of one chat can be shown as one.
func (c *Client) CanonicalChat(ctx context.Context, chat types.JID) types.JID {
	if chat.Server == types.HiddenUserServer {
		if pn, err := c.cli.Store.LIDs.GetPNForLID(ctx, chat); err == nil && !pn.IsEmpty() {
			return pn.ToNonAD()
		}
	}
	return chat.ToNonAD()
}

// ChatName is a human name for a chat ("" if unknown): contact name, or the
// group subject (cached).
func (c *Client) ChatName(ctx context.Context, chat types.JID) string {
	switch chat.Server {
	case types.DefaultUserServer, types.HiddenUserServer:
		ci, err := c.cli.Store.Contacts.GetContact(ctx, chat)
		if err != nil || !ci.Found {
			return ""
		}
		for _, n := range []string{ci.FullName, ci.FirstName, ci.PushName, ci.BusinessName} {
			if n != "" {
				return n
			}
		}
	case types.GroupServer:
		c.groupMu.Lock()
		e, ok := c.groupCache[chat]
		c.groupMu.Unlock()
		if ok && time.Now().Before(e.expires) {
			return e.name
		}
		if !c.cli.IsConnected() {
			return ""
		}
		info, err := c.cli.GetGroupInfo(ctx, chat)
		if err != nil {
			return ""
		}
		c.cacheGroup(chat, info)
		return info.Name
	}
	return ""
}

func (c *Client) cacheGroup(chat types.JID, info *types.GroupInfo) {
	selfOnly := len(info.Participants) == 1 && c.isMe(info.Participants[0])
	c.groupMu.Lock()
	c.groupCache[chat] = groupEntry{selfOnly: selfOnly, name: info.Name, expires: time.Now().Add(groupCacheTTL)}
	c.groupMu.Unlock()
}

func (c *Client) isMe(p types.GroupParticipant) bool {
	for _, j := range []types.JID{p.JID, p.PhoneNumber, p.LID} {
		if c.isOwnJID(j) {
			return true
		}
	}
	return false
}

func (c *Client) isOwnJID(j types.JID) bool {
	if j.IsEmpty() {
		return false
	}
	if id := c.cli.Store.ID; id != nil && j.Server == types.DefaultUserServer && j.User == id.User {
		return true
	}
	lid := c.cli.Store.LID
	return !lid.IsEmpty() && j.Server == types.HiddenUserServer && j.User == lid.User
}

// IsSelfChat: the "Message yourself" chat or a group whose only member is
// the owner. Group lookups are cached briefly.
func (c *Client) IsSelfChat(ctx context.Context, chat types.JID) bool {
	switch chat.Server {
	case types.DefaultUserServer, types.HiddenUserServer:
		return c.isOwnJID(chat)
	case types.GroupServer:
	default:
		return false
	}
	c.groupMu.Lock()
	e, ok := c.groupCache[chat]
	c.groupMu.Unlock()
	if ok && time.Now().Before(e.expires) {
		return e.selfOnly
	}
	info, err := c.cli.GetGroupInfo(ctx, chat)
	if err != nil {
		c.log.Warn("group info lookup failed", "chat", chat, "err", err)
		return false
	}
	c.cacheGroup(chat, info)
	return len(info.Participants) == 1 && c.isMe(info.Participants[0])
}
