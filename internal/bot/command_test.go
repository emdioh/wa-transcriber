package bot

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/protobuf/proto"
)

func TestUnifiedTOverloads(t *testing.T) {
	e := newEnv(t)
	tr := &fakeTr{text: "hello world"}
	e.bot.Transcriber = tr

	// 1. Replying to a voice note with !t, !transcribe, !transcription, or an unambiguous prefix transcribes it.
	for i, cmdText := range []string{"!t", "!T", "!tr", "!trans", "!transcribe", "!transcription"} {
		cmd := e.msg(friend, true, cmdText)
		voiceID := fmt.Sprintf("VOICE-%d", i)
		cmd.Quoted = &QuotedMessage{
			Quote: Quote{ID: voiceID, Sender: friend},
			Voice: &waE2E.AudioMessage{PTT: proto.Bool(true)},
		}
		e.send(cmd)
		r := e.wa.last(t)
		if r.quote != voiceID || r.text != TranscriptionPrefix+"hello world" {
			t.Fatalf("%s replying to voice note: got %+v", cmdText, r)
		}
	}
	if len(tr.got) != 6 {
		t.Fatalf("transcribed %d times, want 6", len(tr.got))
	}

	// 2. Without a quoted voice note, !t / !tr / !transcribe / !transcription all show status.
	var firstStatus string
	for _, cmdText := range []string{"!t", "!tr", "!trans", "!transcribe", "!transcription"} {
		e.send(e.msg(friend, true, cmdText))
		got := e.wa.last(t).text
		if firstStatus == "" {
			firstStatus = got
		} else if got != firstStatus {
			t.Fatalf("%s status = %q, want %q", cmdText, got, firstStatus)
		}
		for _, want := range []string{"Auto-transcription", "Global: off", "This chat: not set", "Effective: off"} {
			if !strings.Contains(got, want) {
				t.Fatalf("%s status missing %q:\n%s", cmdText, want, got)
			}
		}
	}

	// 3. Replying to a non-voice text message with !t shows status rather than transcribing.
	textReply := e.msg(friend, true, "!t")
	textReply.Quoted = &QuotedMessage{
		Quote: Quote{ID: "TEXT1", Sender: friend, Raw: &waE2E.Message{Conversation: proto.String("hi")}},
	}
	e.send(textReply)
	if e.wa.last(t).text != firstStatus {
		t.Fatalf("!t replying to text message: got %q, want status", e.wa.last(t).text)
	}
	if len(tr.got) != 6 {
		t.Fatalf("unexpected transcription on non-voice quote: got %d", len(tr.got))
	}

	// 4. !t on / !t off (and prefixes) toggle per-chat auto-transcription and write both address forms.
	mOn := e.msg(friend, true, "!t on")
	mOn.ChatAlt = friendL
	e.send(mOn)
	chats := e.bot.Config.Get().Transcription.Chats
	if !chats[friend.String()] || !chats[friendL.String()] {
		t.Fatalf("!t on chats = %v", chats)
	}
	if !strings.Contains(e.wa.last(t).text, "on in this chat") {
		t.Fatalf("!t on reply = %q", e.wa.last(t).text)
	}

	// !t off even while quoting a voice note must change settings, not transcribe.
	mOff := e.msg(friend, true, "!tr off")
	mOff.ChatAlt = friendL
	mOff.Quoted = &QuotedMessage{
		Quote: Quote{ID: "VOICE-SKIP", Sender: friend},
		Voice: &waE2E.AudioMessage{PTT: proto.Bool(true)},
	}
	e.send(mOff)
	chats = e.bot.Config.Get().Transcription.Chats
	if chats[friend.String()] || chats[friendL.String()] {
		t.Fatalf("!tr off chats = %v", chats)
	}
	if len(tr.got) != 6 {
		t.Fatalf("!tr off with voice quote should not transcribe: got %d", len(tr.got))
	}

	// 5. !t global on / off.
	e.send(e.msg(friend, true, "!t global on"))
	if !e.bot.Config.Get().Transcription.Global {
		t.Fatal("!t global on did not set Global=true")
	}
	e.send(e.msg(friend, true, "!transcribe global off"))
	if e.bot.Config.Get().Transcription.Global {
		t.Fatal("!transcribe global off did not set Global=false")
	}

	// 6. Invalid arguments.
	e.send(e.msg(friend, true, "!t bogus"))
	if !strings.Contains(e.wa.last(t).text, "Invalid arguments") {
		t.Fatalf("!t bogus reply = %q", e.wa.last(t).text)
	}
}

func TestPrefixMatchingSelfChat(t *testing.T) {
	e := newEnv(t)
	resets := 0
	e.bot.Reset = func(context.Context) error { resets++; return nil }

	// !s -> !status
	e.send(e.msg(me, true, "!s"))
	if !strings.Contains(e.wa.last(t).text, "wa-transcriber test") {
		t.Fatalf("!s reply = %q", e.wa.last(t).text)
	}

	// !h -> !help
	e.send(e.msg(me, true, "!h"))
	if got := e.wa.last(t).text; got != e.bot.helpText() {
		t.Fatalf("!h reply = %q, want help", got)
	}

	// !r -> !reset, then !res confirm -> confirms reset
	e.send(e.msg(me, true, "!r"))
	if !strings.Contains(e.wa.last(t).text, "!reset confirm") {
		t.Fatalf("!r reply = %q", e.wa.last(t).text)
	}
	e.send(e.msg(me, true, "!res confirm"))
	if resets != 1 {
		t.Fatalf("resets = %d, want 1", resets)
	}

	// !p (with Experiments == nil) -> !password, preserving password case and deleting command message.
	pwMsg := e.msg(me, true, "!p Sup3rSecret")
	e.send(pwMsg)
	hash := e.bot.Config.Get().Web.PasswordHash
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("Sup3rSecret")) != nil {
		t.Fatal("!p did not preserve password case")
	}
	if len(e.wa.deleted) != 1 || e.wa.deleted[0] != pwMsg.ID {
		t.Fatalf("!p command message not deleted: %v", e.wa.deleted)
	}

	// Every prefix of !transcribe / !transcription resolves unambiguously.
	for _, p := range []string{"!t", "!tr", "!tra", "!tran", "!trans", "!transc", "!transcr", "!transcri", "!transcrib", "!transcrip", "!transcript", "!transcribe", "!transcription"} {
		e.send(e.msg(me, true, p))
		if !strings.Contains(e.wa.last(t).text, "Auto-transcription") {
			t.Fatalf("%s reply = %q, want auto-transcription state", p, e.wa.last(t).text)
		}
	}
}

func TestPrefixAmbiguityAndChatScoping(t *testing.T) {
	e := newEnv(t)
	prober := &fakeProber{}
	done := make(chan struct{}, 2)
	e.bot.Experiments = &Experiment{
		Prober: prober,
		Sleep:  func(context.Context, time.Duration) error { return nil },
		OnDone: func() { done <- struct{}{} },
	}

	// In self-chat with Experiments enabled, !p matches both !password and !probe.
	e.send(e.msg(me, true, "!p"))
	r := e.wa.last(t).text
	if !strings.Contains(r, "Ambiguous command !p") || !strings.Contains(r, "!password, !probe") {
		t.Fatalf("!p in self-chat = %q, want ambiguity listing !password, !probe", r)
	}
	if e.bot.Config.Get().Web.PasswordHash != "" {
		t.Fatal("ambiguous !p must not run !password")
	}
	if len(prober.snapshot()) != 0 {
		t.Fatal("ambiguous !p must not run !probe")
	}

	// Disambiguated prefixes work in self-chat.
	e.send(e.msg(me, true, "!pa"))
	if e.bot.Config.Get().Web.PasswordHash == "" {
		t.Fatal("!pa did not run !password")
	}

	prSelf := e.msg(me, true, "!pr")
	prSelf.Quoted = quotedVoice()
	e.send(prSelf)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("!pr in self-chat did not run !probe")
	}

	// In a non-self chat, !password is not valid, so !p unambiguously runs !probe.
	prFriend := e.msg(friend, true, "!p")
	prFriend.Quoted = quotedVoice()
	e.send(prFriend)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("!p in non-self chat did not run !probe")
	}
}

func TestTChatsCommandNoAmbiguityWithT(t *testing.T) {
	e := newEnv(t)
	e.bot.Chats = NewChatTracker()
	e.bot.Chats.Record(ChatEntry{Key: friend.String(), Name: "Anna", LastSeen: t0})

	// In self-chat, exact match !t must win over !tchats (no ambiguity).
	e.send(e.msg(me, true, "!t"))
	if !strings.Contains(e.wa.last(t).text, "Auto-transcription") {
		t.Fatalf("!t with !tchats registered = %q", e.wa.last(t).text)
	}

	// !tr / !trans still match transcription unambiguously.
	e.send(e.msg(me, true, "!tr on"))
	if !strings.Contains(e.wa.last(t).text, "on in this chat") {
		t.Fatalf("!tr on = %q", e.wa.last(t).text)
	}

	// !tc, !tch, and !tchats invoke !tchats in self-chat.
	for _, c := range []string{"!tc", "!tch", "!tchats"} {
		e.send(e.msg(me, true, c))
		if !strings.Contains(e.wa.last(t).text, "Recent chats:") || !strings.Contains(e.wa.last(t).text, "Anna") {
			t.Fatalf("%s = %q, want recent chats list", c, e.wa.last(t).text)
		}
	}

	// In a non-self chat, !tchats (and !tc) are restricted to self-chat by default and stay silent.
	before := len(e.wa.replies)
	e.send(e.msg(friend, true, "!tchats"))
	e.send(e.msg(friend, true, "!tc"))
	if len(e.wa.replies) != before {
		t.Fatalf("!tchats answered outside self-chat: replies=%v", e.wa.replies[before:])
	}

	// !t still works in non-self chat.
	e.send(e.msg(friend, true, "!t"))
	if !strings.Contains(e.wa.last(t).text, "Auto-transcription") {
		t.Fatalf("!t in non-self chat = %q", e.wa.last(t).text)
	}
}

func TestAmbiguousCustomCommandsAndAliasDisplay(t *testing.T) {
	e := newEnv(t)
	cmds := append(slices.Clone(defaultCommands),
		command{
			name: "!restart",
			run: func(b *Bot, ctx context.Context, m *Message, _ []string) {
				b.reply(ctx, m, "restarting")
			},
		},
		command{
			name: "!transcribex",
			run: func(b *Bot, ctx context.Context, m *Message, _ []string) {
				b.reply(ctx, m, "transcribex")
			},
		},
	)
	e.bot.cmds = cmds

	for _, p := range []string{"!r", "!re", "!res"} {
		e.send(e.msg(me, true, p))
		r := e.wa.last(t).text
		if !strings.Contains(r, "Ambiguous command "+p) || !strings.Contains(r, "!reset, !restart") {
			t.Fatalf("%s reply = %q", p, r)
		}
	}
	e.send(e.msg(me, true, "!rest"))
	if e.wa.last(t).text != "restarting" {
		t.Fatalf("!rest reply = %q", e.wa.last(t).text)
	}

	// Prefix "!transcrib" matches alias "!transcribe" and "!transcribex": candidate list shows matching names.
	e.send(e.msg(me, true, "!transcrib"))
	if r := e.wa.last(t).text; !strings.Contains(r, "!transcribe, !transcribex") {
		t.Fatalf("!transcrib reply = %q, want !transcribe, !transcribex", r)
	}
}

func TestSelfChatRestrictionAndUnknownCommands(t *testing.T) {
	e := newEnv(t)
	soloGroup := types.NewJID("120363000001", types.GroupServer)
	sharedGroup := types.NewJID("120363000002", types.GroupServer)
	e.wa.self[soloGroup] = true

	// 1. Both direct self-chat ("Message yourself") and a single-member group
	//    reply with !help on unknown !commands and execute self-chat commands.
	for _, selfChat := range []types.JID{me, soloGroup} {
		for _, unknown := range []string{"!unknown", "!foo", "!?", "!", "!!!", "!probe", "!tfoo", "!statusx"} {
			m := e.msg(selfChat, true, unknown)
			m.IsGroup = selfChat.Server == types.GroupServer
			e.send(m)
			if got := e.wa.last(t).text; got != e.bot.helpText() {
				t.Fatalf("self chat %v, %q: got %q, want !help", selfChat, unknown, got)
			}
		}
		m := e.msg(selfChat, true, "!s")
		m.IsGroup = selfChat.Server == types.GroupServer
		e.send(m)
		if !strings.Contains(e.wa.last(t).text, "wa-transcriber test") {
			t.Fatalf("self chat %v, !s: got %q", selfChat, e.wa.last(t).text)
		}
	}

	// 2. Non-self chats (1-to-1 with a contact or multi-member group) stay silent
	//    on all self-chat-only commands, their prefixes, and unrecognized !words.
	before := len(e.wa.replies)
	ignored := []string{
		"!tchats", "!tc", "!tch",
		"!status", "!s", "!st",
		"!password", "!p", "!pa",
		"!reset", "!r", "!res",
		"!help", "!h",
		"!probe", "!pr",
		"!unknown", "!whatever", "!thanks", "!true", "!test", "!", "!!!", "!?",
	}
	for _, chat := range []types.JID{friend, sharedGroup} {
		for _, text := range ignored {
			m := e.msg(chat, true, text)
			m.IsGroup = chat.Server == types.GroupServer
			e.send(m)
		}
	}
	if len(e.wa.replies) != before {
		t.Fatalf("non-self chat got unexpected replies: %+v", e.wa.replies[before:])
	}

	// 3. Transcription commands still work in shared groups.
	gm := e.msg(sharedGroup, true, "!t on")
	gm.IsGroup = true
	e.send(gm)
	if !e.bot.Config.Get().Transcription.Chats[sharedGroup.String()] {
		t.Fatal("!t on did not work in shared group")
	}

	// 4. Non-owner messages starting with ! are never handled, even in self-chat.
	before = len(e.wa.replies)
	e.send(e.msg(me, false, "!s"))
	e.send(e.msg(me, false, "!unknown"))
	e.send(e.msg(friend, false, "!t on"))
	if len(e.wa.replies) != before {
		t.Fatalf("non-owner got replies: %+v", e.wa.replies[before:])
	}
}

func TestCommandDispatchConcurrent(t *testing.T) {
	e := newEnv(t)
	e.bot.Experiments = &Experiment{Prober: &fakeProber{}}

	inputs := []struct {
		chat types.JID
		text string
	}{
		{me, "!s"},
		{me, "!h"},
		{me, "!p"},
		{me, "!unknown"},
		{me, "!t"},
		{friend, "!t"},
		{friend, "!tr"},
		{friend, "!s"},
		{friend, "!unknown"},
	}

	var wg sync.WaitGroup
	for i := range 20 {
		in := inputs[i%len(inputs)]
		m := &Message{
			Chat:   in.chat,
			Sender: me,
			FromMe: true,
			Text:   in.text,
			ID:     fmt.Sprintf("CONC-%d", i),
			Time:   t0,
			Raw:    &waE2E.Message{Conversation: proto.String(in.text)},
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.bot.Handle(context.Background(), m)
		}()
	}
	wg.Wait()
}
