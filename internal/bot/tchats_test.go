package bot

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	"github.com/emdioh/wa-transcriber/internal/config"
)

// metaFakeWA wraps fakeWA and implements ChatMeta so tests can verify
// CanonicalChat and ChatName resolution.
type metaFakeWA struct {
	*fakeWA
	lidToPN map[types.JID]types.JID
	names   map[types.JID]string
}

func (m *metaFakeWA) CanonicalChat(_ context.Context, chat types.JID) types.JID {
	if pn, ok := m.lidToPN[chat.ToNonAD()]; ok {
		return pn.ToNonAD()
	}
	return chat.ToNonAD()
}

func (m *metaFakeWA) ChatName(_ context.Context, chat types.JID) string {
	return m.names[chat.ToNonAD()]
}

func newTChatsEnv(t *testing.T) (*env, *metaFakeWA) {
	t.Helper()
	e := newEnv(t)
	mw := &metaFakeWA{
		fakeWA:  e.wa,
		lidToPN: map[types.JID]types.JID{},
		names:   map[types.JID]string{},
	}
	e.bot.WA = mw
	e.bot.Chats = NewChatTracker()
	e.bot.Chats.SetNow(func() time.Time { return e.clock })
	return e, mw
}

func TestHandleRecordsSeenChatsAndResolvesNames(t *testing.T) {
	e, mw := newTChatsEnv(t)
	group := types.NewJID("120363000001", types.GroupServer)
	bob := types.NewJID("393332222222", types.DefaultUserServer)

	mw.lidToPN[friendL] = friend
	mw.names[friend] = "Anna"
	mw.names[group] = "Weekend Trip"

	// 1. Plain text message in LID chat resolves to canonical PN + saves alt key + Contact name.
	m1 := e.msg(friendL, false, "hello!")
	e.send(m1)

	// 2. Voice note in group resolves group name via ChatMeta.
	e.clock = e.clock.Add(time.Minute)
	m2 := e.voice(group, false)
	m2.IsGroup = true
	e.send(m2)

	// 3. Incoming DM with Message.ChatName (PushName fallback) when Contacts has no entry.
	e.clock = e.clock.Add(time.Minute)
	m3 := e.msg(bob, false, "hey")
	m3.ChatName = "Bob Push"
	e.send(m3)

	// 4. !tchats in self-chat must NOT record/bump self-chat.
	e.clock = e.clock.Add(time.Minute)
	e.send(e.msg(me, true, "!tchats"))

	recent := e.bot.Chats.Recent(0)
	if len(recent) != 3 {
		t.Fatalf("recent = %+v, want 3 chats (excluding self-chat from !tchats)", recent)
	}
	if recent[0].Key != bob.String() || recent[0].Name != "Bob Push" {
		t.Fatalf("recent[0] = %+v, want Bob Push", recent[0])
	}
	if recent[1].Key != group.String() || recent[1].Name != "Weekend Trip" || !recent[1].IsGroup {
		t.Fatalf("recent[1] = %+v, want Weekend Trip", recent[1])
	}
	if recent[2].Key != friend.String() || recent[2].Name != "Anna" || len(recent[2].AltKeys) != 1 || recent[2].AltKeys[0] != friendL.String() {
		t.Fatalf("recent[2] = %+v, want Anna with alt %s", recent[2], friendL)
	}
}

func TestTChatsEmpty(t *testing.T) {
	e, _ := newTChatsEnv(t)
	e.send(e.msg(me, true, "!tchats"))
	if got := e.wa.last(t).text; !strings.Contains(got, "No recent chats") {
		t.Fatalf("empty !tchats = %q", got)
	}
	// Bare number without an active list is ignored silently.
	before := len(e.wa.replies)
	e.send(e.msg(me, true, "1"))
	if len(e.wa.replies) != before {
		t.Fatalf("bare number with no active snapshot should be ignored: %v", e.wa.replies[before:])
	}
}

func TestTChatsLists10RecentAndInteractiveToggle(t *testing.T) {
	e, mw := newTChatsEnv(t)
	// Record 12 chats at increasing timestamps; chat 11 is newest, chat 0 is oldest.
	chats := make([]types.JID, 12)
	for i := range 12 {
		chats[i] = types.NewJID(fmt.Sprintf("3933300000%02d", i), types.DefaultUserServer)
		if i != 10 { // leave chat 10 unnamed to test fallback display
			mw.names[chats[i]] = fmt.Sprintf("Chat %02d", i)
		}
		e.clock = t0.Add(time.Duration(i) * time.Minute)
		m := e.msg(chats[i], false, "hi")
		if i == 11 {
			m.ChatAlt = friendL
		}
		e.send(m)
	}

	// Set manual overrides on Chat 11 (on) and Chat 09 (off); global is off.
	_ = e.bot.Config.Update(func(c *config.Config) {
		c.Transcription.Global = false
		c.Transcription.Chats = map[string]bool{
			chats[11].String(): true,
			friendL.String():   true,
			chats[9].String():  false,
		}
	})

	e.clock = t0.Add(12 * time.Minute)
	e.send(e.msg(me, true, "!tchats"))
	reply := e.wa.last(t).text

	// Should list 1..10 (Chat 11 down to Chat 02) and NOT Chat 00 or Chat 01.
	for _, want := range []string{
		"1. Chat 11 — on",
		"2. +393330000010 — default (off)",
		"3. Chat 09 — off",
		"10. Chat 02 — default (off)",
		"1–10",
	} {
		if !strings.Contains(reply, want) {
			t.Fatalf("!tchats reply missing %q:\n%s", want, reply)
		}
	}
	if strings.Contains(reply, "Chat 01") || strings.Contains(reply, "Chat 00") {
		t.Fatalf("!tchats listed more than 10 chats:\n%s", reply)
	}

	// Bare number "1" toggles Chat 11 from on -> off, writing BOTH PN and LID.
	e.clock = e.clock.Add(time.Minute)
	e.send(e.msg(me, true, "1"))
	if got := e.wa.last(t).text; !strings.Contains(got, "Chat 11: off") {
		t.Fatalf("reply to '1' = %q", got)
	}
	cfgChats := e.bot.Config.Get().Transcription.Chats
	if cfgChats[chats[11].String()] || cfgChats[friendL.String()] {
		t.Fatalf("Chat 11 not turned off for both keys: %v", cfgChats)
	}

	// Bare number "2" toggles Chat 10 from default (off) -> override on.
	e.clock = e.clock.Add(4 * time.Minute) // still within refreshed 5m TTL
	e.send(e.msg(me, true, "2"))
	if got := e.wa.last(t).text; !strings.Contains(got, "+393330000010: on") {
		t.Fatalf("reply to '2' = %q", got)
	}
	if v, ok := e.bot.Config.Get().Transcription.Override(chats[10].String()); !ok || !v {
		t.Fatalf("Chat 10 not overridden to on: %v %v", v, ok)
	}

	// TTL was refreshed on '2': 4 more minutes later (9 min after !tchats) toggle still works!
	e.clock = e.clock.Add(4 * time.Minute)
	e.send(e.msg(me, true, "2"))
	if got := e.wa.last(t).text; !strings.Contains(got, "+393330000010: off") {
		t.Fatalf("refreshed TTL toggle failed: %q", got)
	}

	// Bare number in a non-self chat must be silently ignored even while snapshot is active.
	before := len(e.wa.replies)
	e.send(e.msg(friend, true, "1"))
	if len(e.wa.replies) != before {
		t.Fatalf("bare number in non-self chat triggered reply: %v", e.wa.replies[before:])
	}

	// Bare number from another user in self-chat must be ignored.
	e.send(e.msg(me, false, "1"))
	if len(e.wa.replies) != before {
		t.Fatalf("bare number from non-owner triggered reply: %v", e.wa.replies[before:])
	}

	// Explicit !tchats <n> on|off|default|reset.
	e.send(e.msg(me, true, "!tchats 3 on"))
	if got := e.wa.last(t).text; !strings.Contains(got, "Chat 09: on") {
		t.Fatalf("!tchats 3 on = %q", got)
	}
	if v, ok := e.bot.Config.Get().Transcription.Override(chats[9].String()); !ok || !v {
		t.Fatalf("Chat 09 override = %v %v, want true", v, ok)
	}

	e.send(e.msg(me, true, "!tchats 3 default"))
	if got := e.wa.last(t).text; !strings.Contains(got, "Chat 09: default (off)") {
		t.Fatalf("!tchats 3 default = %q", got)
	}
	if _, ok := e.bot.Config.Get().Transcription.Override(chats[9].String()); ok {
		t.Fatal("Chat 09 override not cleared by default")
	}

	e.send(e.msg(me, true, "!tchats 1 reset"))
	if _, ok := e.bot.Config.Get().Transcription.Override(chats[11].String(), friendL.String()); ok {
		t.Fatal("Chat 11 overrides not cleared by reset")
	}

	// !tchats <n> toggles via command form.
	e.send(e.msg(me, true, "!tc 10"))
	if got := e.wa.last(t).text; !strings.Contains(got, "Chat 02: on") {
		t.Fatalf("!tc 10 = %q", got)
	}

	// After TTL expires, bare numbers are ignored silently as normal messages.
	e.clock = e.clock.Add(TChatsTTL + time.Second)
	before = len(e.wa.replies)
	e.send(e.msg(me, true, "1"))
	if len(e.wa.replies) != before {
		t.Fatalf("expired snapshot accepted bare number: %v", e.wa.replies[before:])
	}

	// !tchats <n> after expiry tells the owner to run !tchats first.
	e.send(e.msg(me, true, "!tchats 1"))
	if got := e.wa.last(t).text; !strings.Contains(got, "Send !tchats first") {
		t.Fatalf("expired !tchats 1 = %q", got)
	}
}

func TestTChatsRangeErrorsSelfChatLabelAndItalian(t *testing.T) {
	e, mw := newTChatsEnv(t)
	mw.names[friend] = "Anna"

	// Record a voice note in self-chat and a message in friend.
	e.send(e.voice(me, true))
	e.clock = e.clock.Add(time.Minute)
	e.send(e.msg(friend, false, "ciao"))

	// English list labels self-chat clearly and reports out-of-range numbers.
	e.send(e.msg(me, true, "!tchats"))
	reply := e.wa.last(t).text
	if !strings.Contains(reply, "1. Anna — default (off)") || !strings.Contains(reply, "2. This chat — default (off)") {
		t.Fatalf("self-chat labeling reply:\n%s", reply)
	}
	e.send(e.msg(me, true, "5"))
	if got := e.wa.last(t).text; !strings.Contains(got, "between 1 and 2") {
		t.Fatalf("out-of-range bare number = %q", got)
	}
	e.send(e.msg(me, true, "!tchats nope"))
	if got := e.wa.last(t).text; !strings.Contains(got, "Invalid arguments") {
		t.Fatalf("bad arg = %q", got)
	}
	e.send(e.msg(me, true, "!tchats 1 bogus"))
	if got := e.wa.last(t).text; !strings.Contains(got, "Invalid arguments") {
		t.Fatalf("bad mode = %q", got)
	}

	// Switch language to Italian and verify all !tchats replies & !help.
	_ = e.bot.Config.Update(func(c *config.Config) { c.Language = "it" })
	e.send(e.msg(me, true, "!help"))
	if got := e.wa.last(t).text; !strings.Contains(got, "!tchats") {
		t.Fatalf("Italian !help missing !tchats:\n%s", got)
	}

	e.send(e.msg(me, true, "!tchats"))
	itList := e.wa.last(t).text
	for _, want := range []string{"Chat recenti:", "1. Anna — predefinita (disattiva)", "2. Questa chat — predefinita (disattiva)", "Rispondi con un numero (1–2)"} {
		if !strings.Contains(itList, want) {
			t.Fatalf("Italian !tchats missing %q:\n%s", want, itList)
		}
	}

	e.send(e.msg(me, true, "1"))
	if got := e.wa.last(t).text; !strings.Contains(got, "Anna: attiva") {
		t.Fatalf("Italian toggle = %q", got)
	}
	e.send(e.msg(me, true, "!tchats 1 default"))
	if got := e.wa.last(t).text; !strings.Contains(got, "Anna: predefinita (disattiva)") {
		t.Fatalf("Italian default = %q", got)
	}
}

func TestTChatsConcurrent(t *testing.T) {
	e, mw := newTChatsEnv(t)
	for i := range 5 {
		j := types.NewJID(fmt.Sprintf("3933300001%02d", i), types.DefaultUserServer)
		mw.names[j] = fmt.Sprintf("Peer %d", i)
		e.bot.Chats.Record(ChatEntry{Key: j.String(), Name: mw.names[j], LastSeen: t0.Add(time.Duration(i) * time.Second)})
	}
	e.send(e.msg(me, true, "!tchats"))

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var txt string
			switch i % 3 {
			case 0:
				txt = "!tchats"
			case 1:
				txt = fmt.Sprintf("%d", (i%5)+1)
			case 2:
				txt = fmt.Sprintf("!tchats %d default", (i%5)+1)
			}
			m := &Message{
				Chat:   me,
				Sender: me,
				FromMe: true,
				Text:   txt,
				ID:     fmt.Sprintf("TC-CONC-%d", i),
				Time:   t0,
				Raw:    &waE2E.Message{Conversation: proto.String(txt)},
			}
			e.bot.Handle(context.Background(), m)
		}(i)
	}
	wg.Wait()
}
