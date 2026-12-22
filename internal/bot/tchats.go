package bot

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/emdioh/wa-transcriber/internal/config"
)

const (
	// TChatsLimit is how many recent chats !tchats lists.
	TChatsLimit = 10
	// TChatsTTL is how long a !tchats numbered list stays active for bare-number toggles.
	TChatsTTL = 5 * time.Minute
)

type tchatsSnapshot struct {
	entries []ChatEntry
	expires time.Time
}

// parseChatIndex parses a bare 1..TChatsLimit ASCII integer reply.
func parseChatIndex(s string) (int, bool) {
	if s == "" || len(s) > 2 {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > TChatsLimit {
		return 0, false
	}
	return n, true
}

func (b *Bot) hasActiveTChats(chat types.JID) bool {
	if chat.IsEmpty() {
		return false
	}
	key := chat.ToNonAD().String()
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	snap, ok := b.tchatsSnap[key]
	if !ok {
		return false
	}
	if now.After(snap.expires) {
		delete(b.tchatsSnap, key)
		return false
	}
	return true
}

func (b *Bot) cmdTChats(ctx context.Context, m *Message, rawArgs []string) {
	args := lower(rawArgs)
	switch len(args) {
	case 0:
		b.listTChats(ctx, m)
	case 1:
		n, err := strconv.Atoi(args[0])
		if err != nil {
			b.reply(ctx, m, b.t(msgInvalidArgs, b.t(msgTChatsUsage)))
			return
		}
		b.applyTChatsAction(ctx, m, n, "toggle")
	case 2:
		n, err := strconv.Atoi(args[0])
		if err != nil {
			b.reply(ctx, m, b.t(msgInvalidArgs, b.t(msgTChatsUsage)))
			return
		}
		switch args[1] {
		case "on", "off", "default", "reset":
			b.applyTChatsAction(ctx, m, n, args[1])
		default:
			b.reply(ctx, m, b.t(msgInvalidArgs, b.t(msgTChatsUsage)))
		}
	default:
		b.reply(ctx, m, b.t(msgInvalidArgs, b.t(msgTChatsUsage)))
	}
}

func (b *Bot) listTChats(ctx context.Context, m *Message) {
	var entries []ChatEntry
	if b.Chats != nil {
		entries = b.Chats.Recent(TChatsLimit)
	}
	if len(entries) == 0 {
		b.reply(ctx, m, b.t(msgTChatsEmpty))
		return
	}

	selfKey := m.Chat.ToNonAD().String()
	now := b.now()
	b.mu.Lock()
	if b.tchatsSnap == nil {
		b.tchatsSnap = map[string]tchatsSnapshot{}
	}
	b.tchatsSnap[selfKey] = tchatsSnapshot{
		entries: entries,
		expires: now.Add(TChatsTTL),
	}
	b.mu.Unlock()

	tr := b.Config.Get().Transcription
	lines := make([]string, len(entries))
	for i, e := range entries {
		lines[i] = fmt.Sprintf("%d. %s — %s", i+1, b.chatLabel(e, selfKey), b.chatStateText(tr, e))
	}
	b.reply(ctx, m, b.t(msgTChatsHeader, strings.Join(lines, "\n"), b.t(msgTChatsPrompt, len(entries))))
}

func (b *Bot) onTChatsNumber(ctx context.Context, m *Message, n int) {
	if !b.WA.IsSelfChat(ctx, m.Chat) {
		return
	}
	b.applyTChatsAction(ctx, m, n, "toggle")
}

func (b *Bot) applyTChatsAction(ctx context.Context, m *Message, n int, mode string) {
	selfKey := m.Chat.ToNonAD().String()
	now := b.now()

	b.mu.Lock()
	snap, ok := b.tchatsSnap[selfKey]
	if ok && now.After(snap.expires) {
		delete(b.tchatsSnap, selfKey)
		ok = false
	}
	b.mu.Unlock()

	if !ok || len(snap.entries) == 0 {
		b.reply(ctx, m, b.t(msgTChatsNoList))
		return
	}
	if n < 1 || n > len(snap.entries) {
		b.reply(ctx, m, b.t(msgTChatsOutOfRange, len(snap.entries)))
		return
	}

	entry := snap.entries[n-1]
	keys := entry.AllKeys()
	label := b.chatLabel(entry, selfKey)

	var (
		err   error
		state string
	)
	if mode == "default" || mode == "reset" {
		var global bool
		err = b.Config.Update(func(c *config.Config) {
			for _, k := range keys {
				delete(c.Transcription.Chats, k)
			}
			global = c.Transcription.Global
		})
		state = b.t(msgTChatsDefaultState, b.onoff(global))
	} else {
		var next bool
		err = b.Config.Update(func(c *config.Config) {
			if c.Transcription.Chats == nil {
				c.Transcription.Chats = map[string]bool{}
			}
			switch mode {
			case "on":
				next = true
			case "off":
				next = false
			default:
				next = !c.Transcription.Effective(keys...)
			}
			for _, k := range keys {
				c.Transcription.Chats[k] = next
			}
		})
		state = b.onoff(next)
	}

	if err == nil {
		b.mu.Lock()
		if cur, exists := b.tchatsSnap[selfKey]; exists {
			cur.expires = b.now().Add(TChatsTTL)
			b.tchatsSnap[selfKey] = cur
		}
		b.mu.Unlock()
	}
	b.replySaved(ctx, m, err, b.t(msgTChatsUpdated, label, state))
}

func (b *Bot) chatLabel(e ChatEntry, selfKey string) string {
	isSelf := e.MatchesKey(selfKey)
	if e.Name != "" {
		if isSelf {
			return fmt.Sprintf("%s (%s)", e.Name, b.t(msgTChatsSelf))
		}
		return e.Name
	}
	if isSelf {
		return b.t(msgTChatsSelf)
	}
	return e.DisplayName()
}

func (b *Bot) chatStateText(tr config.Transcription, e ChatEntry) string {
	if v, ok := tr.Override(e.AllKeys()...); ok {
		return b.onoff(v)
	}
	return b.t(msgTChatsDefaultState, b.onoff(tr.Global))
}
