package bot

import (
	"fmt"

	"github.com/emdioh/wa-transcriber/internal/config"
)

// msgKey identifies one bot reply. Every user-visible string lives in the
// messages table below; TestMessagesComplete fails if a language misses one.
type msgKey int

const (
	msgAmbiguousCommand msgKey = iota
	msgTranscriptionUsage
	msgHelpAdmin
	msgTranscriptionState
	msgAutoOnChat
	msgAutoOffChat
	msgAutoOnGlobal
	msgAutoOffGlobal
	msgInvalidArgs
	msgSaveFailed
	msgResetPrompt
	msgResetUsage
	msgResetNothing
	msgResetDone
	msgPasswordTooShort
	msgPasswordUsage
	msgPasswordSaveFailed
	msgPasswordGenerated
	msgPasswordUpdated
	msgTranscriptionNotConfigured
	msgTranscriptionFailed
	msgNoSpeech
	msgOn
	msgOff
	msgStatusHeader
	msgStatusWhatsApp
	msgStatusOnline
	msgStatusOnlineAs
	msgStatusOffline
	msgStatusLastMessage
	msgStatusLastTranscription
	msgStatusTranscription
	msgStatusNotConfigured
	msgNotSet
	msgStatusUptime
	msgStatusCoordination
	msgModeClaim
	msgModeObserve
	msgStatusClock
	msgStatusInterfaces
	msgStatusWebDisabled
	msgStatusWebHeader
	msgStatusNoAddress
	msgNever
	msgAgo
	msgTChatsHeader
	msgTChatsEmpty
	msgTChatsDefaultState
	msgTChatsPrompt
	msgTChatsUsage
	msgTChatsNoList
	msgTChatsOutOfRange
	msgTChatsUpdated
	msgTChatsSelf
	msgStatusDelivery
	msgDeliveryChat
	msgDeliverySelf
	msgDeliveryLocal
	msgDeliverySelfFrom
	msgDeliverySelfFromIn
	msgKeyCount
)

// messages holds every reply, per language. Format verbs must match the
// arguments at the call site; missing entries fall back to English.
var messages = map[string]map[msgKey]string{
	"en": {
		msgAmbiguousCommand: "⚠️ Ambiguous command %s. Did you mean: %s?",
		msgTranscriptionUsage: "ℹ️ Commands (!t, !transcribe, !transcription):\n" +
			"• !t (reply to a voice note): transcribe it\n" +
			"• !t: show the state\n" +
			"• !t on|off: auto-transcription in this chat\n" +
			"• !t global on|off: default for all chats",
		msgHelpAdmin: "Only in this chat:\n" +
			"• !tchats: list recent chats and toggle auto-transcription\n" +
			"• !status: device status\n" +
			"• !password [new]: set the web UI password (random if omitted)\n" +
			"• !reset: unlink WhatsApp and erase everything\n" +
			"• !help: show this help\n" +
			"Any unambiguous prefix works (e.g. !s for !status).",
		msgTranscriptionState: "ℹ️ Auto-transcription\n• Global: %s\n• This chat: %s\n• Effective: %s\n\n%s",
		msgAutoOnChat:         "✅ Auto-transcription on in this chat.",
		msgAutoOffChat:        "✅ Auto-transcription off in this chat.",
		msgAutoOnGlobal:       "✅ Auto-transcription on by default.",
		msgAutoOffGlobal:      "✅ Auto-transcription off by default.",
		msgInvalidArgs:        "⚠️ Invalid arguments.\n\n%s",
		msgSaveFailed:         "⚠️ Could not save the setting.",
		msgResetPrompt: "⚠️ This unlinks WhatsApp and erases all settings, the web password " +
			"and the WiFi networks.\nSend \"!reset confirm\" within 60 seconds to proceed.",
		msgResetUsage:   "ℹ️ Usage: !reset, then !reset confirm",
		msgResetNothing: "ℹ️ Nothing to confirm: send !reset first.",
		msgResetDone: "♻️ Resetting. The device restarts in setup mode; this chat will " +
			"no longer receive replies.",
		msgPasswordTooShort:           "⚠️ The password needs at least %d characters.",
		msgPasswordUsage:              "ℹ️ Usage: !password [new password, no spaces]",
		msgPasswordSaveFailed:         "⚠️ Could not save the password.",
		msgPasswordGenerated:          "🔑 New web UI password: %s",
		msgPasswordUpdated:            "🔑 Web UI password updated.",
		msgTranscriptionNotConfigured: "⚠️ Transcription is not configured yet (open the web UI).",
		msgTranscriptionFailed:        "⚠️ Transcription failed, try again later with !t.",
		msgNoSpeech:                   "(no speech recognised)",
		msgOn:                         "on",
		msgOff:                        "off",
		msgStatusHeader:               "📟 wa-transcriber %s\n",
		msgStatusWhatsApp:             "• WhatsApp: %s\n",
		msgStatusOnline:               "online",
		msgStatusOnlineAs:             "online as +%s",
		msgStatusOffline:              "offline",
		msgStatusLastMessage:          "• Last message seen: %s\n",
		msgStatusLastTranscription:    "• Last transcription: %s\n",
		msgStatusTranscription:        "• Transcription: %s, global %s, %d chat override(s)\n",
		msgStatusNotConfigured:        "not configured",
		msgNotSet:                     "not set",
		msgStatusUptime:               "• Uptime: %s\n",
		msgStatusCoordination:         "• Coordination: %s, claims %d, stood down %d, took over %d\n",
		msgModeClaim:                  "claim",
		msgModeObserve:                "observe-only",
		msgStatusClock:                "• Clock: ⚠ not synced when WhatsApp was connected\n",
		msgStatusInterfaces:           "• Interfaces: %s\n",
		msgStatusWebDisabled:          "• Web UI: disabled",
		msgStatusWebHeader:            "• Web UI:\n%s",
		msgStatusNoAddress:            "no network address",
		msgNever:                      "never",
		msgAgo:                        "%s (%s ago)",
		msgTChatsHeader:               "ℹ️ Recent chats:\n%s\n\n%s",
		msgTChatsEmpty:                "ℹ️ No recent chats seen yet.",
		msgTChatsDefaultState:         "default (%s)",
		msgTChatsPrompt:               "Reply with a number (1–%d) or !tchats <n> [on|off|default] to change.",
		msgTChatsUsage:                "ℹ️ Usage: !tchats, then reply with a number or !tchats <n> [on|off|default]",
		msgTChatsNoList:               "ℹ️ Send !tchats first to list recent chats.",
		msgTChatsOutOfRange:           "⚠️ Choose a number between 1 and %d.",
		msgTChatsUpdated:              "✅ %s: %s",
		msgTChatsSelf:                 "This chat",
		msgStatusDelivery:             "• Delivery: %s\n",
		msgDeliveryChat:               "original chat",
		msgDeliverySelf:               "self-chat",
		msgDeliveryLocal:              "web UI only",
		msgDeliverySelfFrom:           "🎤 From %s:\n%s",
		msgDeliverySelfFromIn:         "🎤 From %s in %s:\n%s",
	},
	"it": {
		msgAmbiguousCommand: "⚠️ Comando ambiguo %s. Intendevi: %s?",
		msgTranscriptionUsage: "ℹ️ Comandi (!t, !transcribe, !transcription):\n" +
			"• !t (rispondi a un vocale): trascrivilo\n" +
			"• !t: mostra lo stato\n" +
			"• !t on|off: trascrizione automatica in questa chat\n" +
			"• !t global on|off: impostazione predefinita per tutte le chat",
		msgHelpAdmin: "Solo in questa chat:\n" +
			"• !tchats: elenca le chat recenti e attiva/disattiva la trascrizione\n" +
			"• !status: stato del dispositivo\n" +
			"• !password [nuova]: imposta la password della web UI (casuale se omessa)\n" +
			"• !reset: scollega WhatsApp e cancella tutto\n" +
			"• !help: mostra questo aiuto\n" +
			"Qualsiasi prefisso non ambiguo funziona (es. !s per !status).",
		msgTranscriptionState: "ℹ️ Trascrizione automatica\n• Globale: %s\n• Questa chat: %s\n• In vigore: %s\n\n%s",
		msgAutoOnChat:         "✅ Trascrizione automatica attivata in questa chat.",
		msgAutoOffChat:        "✅ Trascrizione automatica disattivata in questa chat.",
		msgAutoOnGlobal:       "✅ Trascrizione automatica attivata per impostazione predefinita.",
		msgAutoOffGlobal:      "✅ Trascrizione automatica disattivata per impostazione predefinita.",
		msgInvalidArgs:        "⚠️ Argomenti non validi.\n\n%s",
		msgSaveFailed:         "⚠️ Impossibile salvare l'impostazione.",
		msgResetPrompt: "⚠️ Questo scollega WhatsApp e cancella tutte le impostazioni, la password " +
			"della web UI e le reti WiFi.\nInvia \"!reset confirm\" entro 60 secondi per procedere.",
		msgResetUsage:   "ℹ️ Uso: !reset, poi !reset confirm",
		msgResetNothing: "ℹ️ Niente da confermare: invia prima !reset.",
		msgResetDone: "♻️ Ripristino in corso. Il dispositivo si riavvia in modalità " +
			"configurazione; questa chat non riceverà più risposte.",
		msgPasswordTooShort:           "⚠️ La password deve avere almeno %d caratteri.",
		msgPasswordUsage:              "ℹ️ Uso: !password [nuova password, senza spazi]",
		msgPasswordSaveFailed:         "⚠️ Impossibile salvare la password.",
		msgPasswordGenerated:          "🔑 Nuova password della web UI: %s",
		msgPasswordUpdated:            "🔑 Password della web UI aggiornata.",
		msgTranscriptionNotConfigured: "⚠️ La trascrizione non è ancora configurata (apri la web UI).",
		msgTranscriptionFailed:        "⚠️ Trascrizione non riuscita, riprova più tardi con !t.",
		msgNoSpeech:                   "(nessun parlato riconosciuto)",
		msgOn:                         "attiva",
		msgOff:                        "disattiva",
		msgStatusHeader:               "📟 wa-transcriber %s\n",
		msgStatusWhatsApp:             "• WhatsApp: %s\n",
		msgStatusOnline:               "online",
		msgStatusOnlineAs:             "online come +%s",
		msgStatusOffline:              "offline",
		msgStatusLastMessage:          "• Ultimo messaggio visto: %s\n",
		msgStatusLastTranscription:    "• Ultima trascrizione: %s\n",
		msgStatusTranscription:        "• Trascrizione: %s, globale %s, %d chat con impostazione propria\n",
		msgStatusNotConfigured:        "non configurata",
		msgNotSet:                     "non impostata",
		msgStatusUptime:               "• Attivo da: %s\n",
		msgStatusCoordination:         "• Coordinamento: %s, richieste %d, rinunce %d, sostituzioni %d\n",
		msgModeClaim:                  "claim",
		msgModeObserve:                "solo osservazione",
		msgStatusClock:                "• Orologio: ⚠ non sincronizzato quando WhatsApp si è collegato\n",
		msgStatusInterfaces:           "• Interfacce: %s\n",
		msgStatusWebDisabled:          "• Web UI: disattivata",
		msgStatusWebHeader:            "• Web UI:\n%s",
		msgStatusNoAddress:            "nessun indirizzo di rete",
		msgNever:                      "mai",
		msgAgo:                        "%s (%s fa)",
		msgTChatsHeader:               "ℹ️ Chat recenti:\n%s\n\n%s",
		msgTChatsEmpty:                "ℹ️ Nessuna chat recente vista finora.",
		msgTChatsDefaultState:         "predefinita (%s)",
		msgTChatsPrompt:               "Rispondi con un numero (1–%d) o !tchats <n> [on|off|default] per cambiare.",
		msgTChatsUsage:                "ℹ️ Uso: !tchats, poi rispondi con un numero o !tchats <n> [on|off|default]",
		msgTChatsNoList:               "ℹ️ Invia prima !tchats per elencare le chat recenti.",
		msgTChatsOutOfRange:           "⚠️ Scegli un numero tra 1 e %d.",
		msgTChatsUpdated:              "✅ %s: %s",
		msgTChatsSelf:                 "Questa chat",
		msgStatusDelivery:             "• Consegna: %s\n",
		msgDeliveryChat:               "chat originale",
		msgDeliverySelf:               "chat personale",
		msgDeliveryLocal:              "solo web UI",
		msgDeliverySelfFrom:           "🎤 Da %s:\n%s",
		msgDeliverySelfFromIn:         "🎤 Da %s in %s:\n%s",
	},
}

// language is the configured reply language, English when unset or unknown.
func (b *Bot) language() string {
	if b.Config != nil {
		return config.NormalizeLanguage(b.Config.Get().Language)
	}
	return config.DefaultLanguage
}

// t returns the reply for key in the configured language, formatted with args.
func (b *Bot) t(key msgKey, args ...any) string {
	text, ok := messages[b.language()][key]
	if !ok {
		text = messages[config.DefaultLanguage][key]
	}
	if len(args) == 0 {
		return text
	}
	return fmt.Sprintf(text, args...)
}

// helpText is the !help reply: the command list plus the admin-only part.
func (b *Bot) helpText() string {
	return b.t(msgTranscriptionUsage) + "\n\n" + b.t(msgHelpAdmin)
}

// onoff renders a boolean for the configured language.
func (b *Bot) onoff(v bool) string {
	if v {
		return b.t(msgOn)
	}
	return b.t(msgOff)
}

// deliveryLabel renders a delivery mode for the configured language.
func (b *Bot) deliveryLabel(mode string) string {
	switch config.NormalizeDelivery(mode) {
	case config.DeliverySelf:
		return b.t(msgDeliverySelf)
	case config.DeliveryLocal:
		return b.t(msgDeliveryLocal)
	default:
		return b.t(msgDeliveryChat)
	}
}
