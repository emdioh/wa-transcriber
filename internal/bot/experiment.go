package bot

import (
	"context"
	"time"

	"go.mau.fi/whatsmeow/types"
)

// ProbeVariant identifies one step of the M2 invisible-signals experiment.
type ProbeVariant string

const (
	ProbeV1 ProbeVariant = "V1" // empty reaction with GroupingKey = "wat/claim/1"
	ProbeV2 ProbeVariant = "V2" // empty reaction without GroupingKey (control)
	ProbeV3 ProbeVariant = "V3" // text reply with ContextInfo.ConversionSource = "wat/1"
	ProbeV4 ProbeVariant = "V4" // text reply with ContextInfo.ConversionData = []byte("wat/1")
	ProbeV5 ProbeVariant = "V5" // text reply with ContextInfo.EntryPointConversionSource = "wat/1"
	ProbeV6 ProbeVariant = "V6" // plain text reply (control)
)

// ProbeInterval is the default delay between consecutive probe variants.
const ProbeInterval = 10 * time.Second

// probeVariants is the fixed order in which !probe sends variants.
var probeVariants = [...]ProbeVariant{
	ProbeV1,
	ProbeV2,
	ProbeV3,
	ProbeV4,
	ProbeV5,
	ProbeV6,
}

// Prober sends a single M2 experiment probe variant and returns the sent
// message ID.
type Prober interface {
	SendProbe(ctx context.Context, chat types.JID, q Quote, variant ProbeVariant) (string, error)
}

// Experiment holds the M2 experiment wiring for Bot. Leave Bot.Experiments nil
// unless WAT_EXPERIMENTS=1 so the experiment code stays unreachable.
type Experiment struct {
	Prober Prober
	// Interval between variants (defaults to ProbeInterval when <= 0).
	Interval time.Duration
	// Sleep waits d or until ctx is cancelled (defaults to a timer).
	Sleep func(ctx context.Context, d time.Duration) error
	// OnDone, if set, is called when a background probe sequence finishes.
	OnDone func()
}

func (e *Experiment) interval() time.Duration {
	if e.Interval > 0 {
		return e.Interval
	}
	return ProbeInterval
}

func (e *Experiment) sleep(ctx context.Context, d time.Duration) error {
	if e.Sleep != nil {
		return e.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (b *Bot) cmdProbe(ctx context.Context, m *Message) {
	if b.Experiments == nil || b.Experiments.Prober == nil {
		return
	}
	if m.Quoted == nil || m.Quoted.Voice == nil {
		b.reply(ctx, m, "ℹ️ Reply to a voice note with !probe to run the M2 probe.")
		return
	}
	chat := m.Chat
	quote := m.Quoted.Quote
	exp := b.Experiments
	go b.runProbe(ctx, exp, chat, quote)
}

func (b *Bot) runProbe(ctx context.Context, exp *Experiment, chat types.JID, q Quote) {
	defer func() {
		if exp.OnDone != nil {
			exp.OnDone()
		}
	}()
	interval := exp.interval()
	for i, v := range probeVariants {
		if i > 0 {
			if err := exp.sleep(ctx, interval); err != nil {
				b.log().Info("probe-tx aborted", "variant", string(v), "chat", chat, "err", err)
				return
			}
		}
		id, err := exp.Prober.SendProbe(ctx, chat, q, v)
		if err != nil {
			b.log().Error("probe-tx failed", "variant", string(v), "chat", chat, "err", err)
			if ctx.Err() != nil {
				return
			}
			continue
		}
		b.log().Info("probe-tx", "variant", string(v), "id", id, "chat", chat)
	}
}
