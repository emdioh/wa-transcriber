package bot

import (
	"context"
	"slices"
	"strings"
)

// command describes one owner !command in the dispatch registry.
//
// By default a command is restricted to the self-chat ("Message yourself" or a
// single-member group); set anyChat: true only for commands that must work in
// shared chats (transcription and the gated !probe experiment).
//
// To add a new self-chat command (for example !tchats), append an entry to
// defaultCommands with its canonical name and handler; prefix matching and
// self-chat scoping apply automatically.
type command struct {
	// name is the canonical lowercased command name including "!", e.g. "!status".
	name string
	// aliases are alternative lowercased names for the same logical command
	// (e.g. "!transcribe" and "!t" for "!transcription"). Exact matches on any
	// name or alias win over prefix matches, and prefix matches across several
	// names of the same command collapse into a single match.
	aliases []string
	// anyChat permits the command outside the self-chat. Keep false (the
	// default) for every non-transcription command.
	anyChat bool
	// enabled, when non-nil, hides the command completely when it returns false.
	enabled func(*Bot) bool
	// run executes the command. args are the raw (un-lowercased) tokens after
	// the command name.
	run func(*Bot, context.Context, *Message, []string)
}

func (c *command) available(b *Bot, isSelf bool) bool {
	if !c.anyChat && !isSelf {
		return false
	}
	if c.enabled != nil && !c.enabled(b) {
		return false
	}
	return true
}

func (c *command) exactMatch(query string) bool {
	if c.name == query {
		return true
	}
	return slices.Contains(c.aliases, query)
}

func (c *command) prefixMatch(query string) (string, bool) {
	if strings.HasPrefix(c.name, query) {
		return c.name, true
	}
	for _, a := range c.aliases {
		if strings.HasPrefix(a, query) {
			return a, true
		}
	}
	return "", false
}

var defaultCommands = []command{
	{
		name:    "!transcription",
		aliases: []string{"!transcribe", "!t"},
		anyChat: true,
		run:     (*Bot).cmdTranscription,
	},
	{
		name: "!tchats",
		run:  (*Bot).cmdTChats,
	},
	{
		name: "!status",
		run: func(b *Bot, ctx context.Context, m *Message, _ []string) {
			b.reply(ctx, m, b.statusText())
		},
	},
	{
		name: "!password",
		run:  (*Bot).cmdPassword,
	},
	{
		name: "!reset",
		run:  (*Bot).cmdReset,
	},
	{
		name: "!help",
		run: func(b *Bot, ctx context.Context, m *Message, _ []string) {
			b.reply(ctx, m, b.helpText())
		},
	},
	{
		name:    "!probe",
		anyChat: true,
		enabled: func(b *Bot) bool { return b.Experiments != nil },
		run: func(b *Bot, ctx context.Context, m *Message, _ []string) {
			b.cmdProbe(ctx, m)
		},
	},
}

// matchCommand resolves a lowercased !command token against the commands valid
// in the current chat.
//
// Rules:
//  1. Bare "!" (nothing after "!") never matches.
//  2. An exact match on any available command's name or alias wins immediately
//     (so "!t" stays unambiguous even when a "!t..." command like "!tchats"
//     exists in the same chat).
//  3. Otherwise, every available command with at least one name or alias
//     starting with query is collected once (so "!tr" or "!trans" matching
//     both "!transcribe" and "!transcription" resolves unambiguously).
//  4. One match returns (cmd, nil); multiple matches return (nil, sortedNames);
//     zero matches return (nil, nil).
func matchCommand(cmds []command, b *Bot, isSelf bool, query string) (*command, []string) {
	if len(query) <= 1 || query[0] != '!' {
		return nil, nil
	}
	for i := range cmds {
		if !cmds[i].available(b, isSelf) {
			continue
		}
		if cmds[i].exactMatch(query) {
			return &cmds[i], nil
		}
	}
	var matched []*command
	var names []string
	for i := range cmds {
		if !cmds[i].available(b, isSelf) {
			continue
		}
		if name, ok := cmds[i].prefixMatch(query); ok {
			matched = append(matched, &cmds[i])
			names = append(names, name)
		}
	}
	if len(matched) == 1 {
		return matched[0], nil
	}
	if len(matched) > 1 {
		slices.Sort(names)
		return nil, names
	}
	return nil, nil
}

func (b *Bot) commands() []command {
	if b.cmds != nil {
		return b.cmds
	}
	return defaultCommands
}

func (b *Bot) onCommand(ctx context.Context, m *Message) {
	fields := strings.Fields(strings.TrimSpace(m.Text))
	if len(fields) == 0 {
		return
	}
	name := strings.ToLower(fields[0])
	args := fields[1:]

	cmds := b.commands()
	isSelf := b.WA.IsSelfChat(ctx, m.Chat)
	cmd, ambiguous := matchCommand(cmds, b, isSelf, name)
	switch {
	case cmd != nil:
		cmd.run(b, ctx, m, args)
	case len(ambiguous) > 0:
		b.reply(ctx, m, b.t(msgAmbiguousCommand, name, strings.Join(ambiguous, ", ")))
	case isSelf:
		b.reply(ctx, m, b.helpText())
	default:
		if selfCmd, selfAmbig := matchCommand(cmds, b, true, name); selfCmd != nil || len(selfAmbig) > 0 {
			b.log().Info("self-chat command ignored outside the self chat", "cmd", name, "chat", m.Chat)
		}
	}
}
