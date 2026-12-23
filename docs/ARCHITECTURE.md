# wa-transcriber — architecture and decisions

A single static Go binary that links to the owner's WhatsApp account as a
companion device ("linked device"), transcribes voice notes with a cloud
speech-to-text provider, optionally translates them, and posts the result as
a quoted reply from the owner's own account. It is controlled with a few
`!commands` and a small web UI, and is meant to run headless on a minimal
Linux image (Raspberry Pi 1/Zero, Raspberry Pi 2/3, BeagleBone Black,
Cubieboard 1) or in a Docker container.

Companion documents: [STATUS.md](STATUS.md) (what is done and verified),
[PLAN.md](PLAN.md) (remaining milestones, step by step).

---

## 1. Goals and non-goals

Goals:

- transcribe WhatsApp voice notes automatically (per chat or globally) or on
  demand (`!t`), and post the text as a quoted reply;
- optional translation: languages to keep as they are, one target language
  for everything else;
- control through `!commands` that only the account owner can issue;
- web UI: status, WhatsApp pairing, transcription settings, network, logs;
- headless operation: always reachable through LAN + mDNS (`wa.local`), a
  saved WiFi network, or a setup access point;
- minimal footprint: one binary, no Docker/Node/Chromium/Python/ffmpeg on the
  device, fits in 128–256 MB of RAM, low SD-card wear.

Non-goals: a chat client, other messengers, on-device speech recognition in
v1, several WhatsApp accounts per device, Internet exposure of the UI.

## 2. Big decisions (and why)

| # | Decision | Alternatives considered | Why |
|---|---|---|---|
| D1 | **Go + whatsmeow** for WhatsApp | WAHA (Docker, Node, Chromium) as in Megachat; Baileys (Node); Python wrappers | whatsmeow is a pure-Go implementation of the multi-device protocol: one static binary of ~18 MB, ~30–50 MB RAM, cross-compiles to ARMv7. WAHA needs Docker + a headless browser, impossible on a Pi 2 / BeagleBone Black. |
| D2 | **Pure-Go SQLite** (`modernc.org/sqlite`) for the session | `mattn/go-sqlite3` (cgo) | No cgo → `CGO_ENABLED=0` static builds for every architecture without cross toolchains. |
| D3 | **Cloud transcription** (OpenAI, OpenRouter, Gemini) | whisper.cpp on device | A Pi 2 / BeagleBone Black is far too slow for useful local models. Voice notes are Ogg/Opus, which the APIs accept directly: no ffmpeg. |
| D4 | **New repository**, nothing shared with Megachat | Monorepo with the Python client | Megachat is Python and WAHA-based; only behaviour (commands, freshness window, settings shape) was ported, not code. |
| D5 | **Commands = messages sent by the owner** (`IsFromMe`) | A separate admin number, a bot account | The binary is a linked device of the owner's account, so "sent by me" is exactly "the owner". Contacts can never trigger anything. |
| D6 | **Admin commands only in self chats** ("Message yourself", or a group whose only member is the owner) | Any chat | Replies are visible to everyone in the chat; `!status` contains the device IP, `!password` a password. |
| D7 | **Web UI = server-rendered HTML embedded in the binary** | SPA framework, separate static files | Zero build tooling, works on a phone over the setup AP, ~50 lines of JS. |
| D8 | **Logs in RAM only** (ring buffer ≈1% of RAM, 256 KB–4 MB) | Log files on the SD card | SD wear and corruption on power cuts. Trade-off: logs are lost on reboot. |
| D9 | **Config = one JSON file with atomic writes** (temp + fsync + rename + dir fsync) | SQLite table, several files | Tiny, human-readable, survives power cuts. |
| D10 | **Env vars override config, never persisted** (`WAT_*`) | Env only, config only | Docker-friendly bootstrap while the UI stays the normal way; overridden fields are read-only in the UI. |
| D11 | **Process re-executes itself** for `!reset` / unlink | Exit and rely on a supervisor | Works identically on the image, in Docker and on a dev machine. |
| D12 | **Network management inside the binary** (driving `wpa_supplicant` + `hostapd` alongside pure-Go `apsrv` DHCP/DNS and `dhcpc` — no `dnsmasq` or `udhcpc`), **mDNS implemented in Go** | NetworkManager, iwd, avahi, dnsmasq, udhcpc | NetworkManager is too heavy; iwd less portable; avahi is another daemon; pure-Go DHCP/DNS and netlink keep the rootfs barebones. In-binary mDNS also works in Docker with host networking. |
| D13 | **Buildroot** barebones images for all 4 boards (Raspberry Pi 1/Zero, Raspberry Pi 2/3, BeagleBone Black, Cubieboard 1) with read-only root and a `/data` partition | Raspberry Pi OS, Alpine diskless | Smallest image, fastest boot, power-cut safe, one defconfig per board with shared barebones userspace (D19). |
| D14 | **Multi-transcriber coordination through invisible protocol fields** (empty reaction with `groupingKey="wat/claim/1"` as claim, `ContextInfo.conversionSource="wat/1"` tag in the reply) | Visible bot messages, profile "About" text, push name | End-to-end encryption means the server cannot strip extra fields; official clients ignore them. Verified in M2 (2026-12-22, [M2-results.md](experiments/M2-results.md)): 20/20 delivery, p95 950 ms, zero notifications or visible artifacts. |
| D15 | **Plain HTTP** for the UI | Self-signed TLS | The device has no domain for a real certificate; self-signed TLS trains users to click through warnings. Acceptable on a home LAN / WPA2 setup AP; the UI must not be exposed to the Internet. |
| D16 | **A carrier loss never touches the interface address**, and neither does a DHCP rebind: enforced in pure-Go `internal/netmgr/dhcpc` + `netops.AddrReplacePrimary` (replacing the removed BusyBox `udhcpc`/`default.script`), and flushing is an explicit `Ethernet.Flush` teardown | Flush on carrier down (M5 as first designed); BusyBox `udhcpc` + `default.script` | Flushing the address on a carrier blip kills the WhatsApp websocket, in-flight uploads and mDNS sockets — and the boards flap right after boot (wat-f2z.9). `dhcpc` does not drop the address before renewing and applies leases via `netops.AddrReplacePrimary` (`RTM_NEWADDR` with `NLM_F_REPLACE`, a no-op when the lease is unchanged; stale addresses are removed only when the IP actually changes). |
| D17 | **Binary updates from GitHub releases, executed from `/data/bin` with three slots (active / previous / pending) and the read-only factory binary as the bootstrap** | Remounting the rootfs rw and overwriting `/usr/bin/wa-transcriber`; full A/B image updates (RAUC, swupdate); a Docker self-update | A running executable cannot be replaced anyway, and the rootfs is read-only by design (D13). Keeping the runtime binary on `/data` makes an update one file write plus one `exec`: no partition, bootloader or image work, and the factory binary on the read-only root can never be damaged by a failed update. Three slots (current, previous, next) is the most a small card needs for rollback; a try counter in `state.json` turns a crash loop into an automatic rollback. Docker is out on purpose: the scratch image has nothing to exec from a volume. Full-image updates wait for a second root slot. |
| D18 | **Image updates write the inactive of two root slots; the boot partition (FAT) holds the slot choice and a userspace try counter in `/data` flips the boot file back; `/data` is never touched** | RAUC/SWUpdate bundles + U-Boot bootchooser; overwriting the single root in place | Two root partitions are the minimum honest A/B: a slot being written is never the one running, and `/data` (session, settings) does not move, so an image update cannot cost a re-pairing. The slot choice sits in the FAT boot partition (`extlinux.conf` or `cmdline.txt`), and a userspace try counter in `/data` flips the boot file back after three unconfirmed starts (the separate U-Boot `bootcount` step `wat-kfd.6` was dropped). RAUC would work but brings a daemon, a D-Bus and a bundle format for one device class; the health gate we already have (M9) is the same idea in 20 lines. |
| D19 | **Barebones appliance: the binary is PID 1 and the only init** on all 4 boards (`init=/usr/bin/wa-transcriber`, `BR2_INIT_NONE=y`, `BR2_SYSTEM_BIN_SH_NONE=y`, BusyBox disabled). There is no `/bin/sh`, `/etc/inittab`, `/etc/init.d/*`, `getty`, `kmod`, `mdev`, `util-linux`, `dnsmasq`, `iw`, or `wpa_cli`. All WiFi and watchdog drivers are compiled built-in (`=y`) with `CONFIG_FW_LOADER=y`. The rootfs contains only `/usr/bin/wa-transcriber`, `e2fsprogs`, `wpa_supplicant`, `hostapd`, WiFi firmware/regdb, and CA certificates. An opt-in pure-Go diagnostic console replaces `getty` with read-only commands (`help`, `uptime`, `mem`, `mounts`, `ip`, `ps`) plus `reboot` | busybox init + `S00boot`/`S01data`/`rcS` scripts; a real unikernel (TamaGo/Unikraft); a hand-written init in C | Delivers what a unikernel buys — one PID 1 process, minimal attack surface with no shell or package bloat, fast boot, pure-Go MBR/mount/DHCP/DNS/SNTP/console paths — while keeping Linux's hardware drivers and `wpa_supplicant`/`hostapd` for WiFi. Fatal errors log to `/dev/kmsg` and reboot via `boot.Crash` (`internal/proc` owns every `Wait` and reaps orphans). |


## 3. Process layout

```
wa-transcriber (one process, cmd/wa-transcriber)
├── internal/wa           whatsmeow client: pairing, events → bot.Message, sending
├── internal/bot          freshness/dedup filter, !commands, voice-note dispatch, chats & transcripts
├── internal/transcribe   provider clients, language detection, translation, queue
├── internal/web          HTTP UI, sessions, pages, QR rendering, captive portal
├── internal/config       config.json (atomic writes, deep-copy reads)
├── internal/status       runtime state (connected, last message, pairing code)
├── internal/logbuf       RAM ring buffer for logs (tee to stderr)
├── internal/coord        multi-transcriber coordination (claims, tags, watchdog)
├── internal/netmgr       ethernet / WiFi / setup AP / mDNS / DHCP / netops
├── internal/sntp         pure-Go SNTP client for clock sync on barebones images
├── internal/boot         PID 1 init setup: mounts, /data, migration, LEDs, USB reprobe, console, HDMI
├── internal/part         pure-Go MBR writer and BLKPG/BLKRRPART partition ioctls
├── internal/proc         child process tracking and orphan reaper for PID 1
├── internal/watchdog     hardware watchdog keeper (/dev/watchdog)
├── internal/backup       signed/manifested tar.gz backup & atomic restore of /data
├── internal/update       M9 three-slot binary updates from GitHub releases (D17)
├── internal/imageupdate  M10 A/B root-slot OS image updates (D18)
└── internal/flash        M11 SD-to-eMMC installer (BeagleBone Black)
```

Dependency direction: `main` wires everything; `bot` depends only on
`config` and `status` and talks to WhatsApp through the `bot.Messenger`
interface and to transcription through `bot.Transcriber`; `transcribe` and
`web` depend on `config`/`status`; `wa` depends on `bot` only for the
`bot.Message`/`bot.Quote` types. Nothing depends on `main`.

### Device identity shown to WhatsApp

The companion registers itself as a plain **WhatsApp Web session in Chrome on
Ubuntu** (`internal/wa` `init`: `store.SetOSInfo("Ubuntu",
store.GetWAVersion())` and `DeviceProps.PlatformType = CHROME`), so the phone's
"Linked devices" list reads `Chrome (Ubuntu)` instead of an unknown desktop
client; the pair-code request takes its type from the same field. History sync
is asked for as little as possible (one day, one message per chat) and
`RequireFullSync` stays off. These props are part of the pairing handshake
only: a device paired before the change keeps the identity it registered with
until it is paired again.

### Main flow: a voice note arrives

```
whatsmeow event (*events.Message)
  → wa.convert()         ignore status broadcasts/newsletters; extract text,
                         voice (PTT or Ogg/Opus audio), quoted message,
                         alternate chat address (phone number ↔ LID)
  → go bot.Handle()      (own goroutine: never block whatsmeow)
      status.MessageSeen
      record active chat into chats.json (wat-34s; skipped for coord/edits/commands)
      drop edits, messages older than 10 min or than start − 60 s, duplicates
      voice → effective setting on? → resolve delivery mode (chat | self | local, wat-wnp)
              → (if delivery == chat) coord.Acquire
              → transcribe.Service.Transcribe
                 queue slot (1 running, ≤ 8 waiting) → download (≤ 15 MB)
                 → provider call(s) → language check / translation → text
              → record into transcripts.json (wat-wnp) and deliver:
                 chat  → wa.Reply in the source chat ("🎤 " + text, tagged wat/1)
                 self  → send to the owner's self-chat with source chat/sender header
                 local → web UI Recent transcriptions card only (no WhatsApp message)
      own text starting with "!" → command handler
      own bare "1".."10" in self-chat with active !tchats snapshot → toggle chat (wat-8n1)
```

Global and per-chat **delivery modes** (`chat`, `self`, `local`; `wat-wnp`)
control where transcripts are sent: `chat` (default) quotes the voice note in
the original chat, `self` sends the transcript privately to the owner's
self-chat, and `local` keeps it only in `transcripts.json` for the web UI.
Every completed transcription is also appended to `transcripts.json` (bounded
history shown on `/transcription`). Active chats are recorded in `chats.json`
(`wat-34s`) so `!tchats` and the web UI can display friendly chat names and
recent chats without a full WhatsApp history sync.

### Commands

| Command | Where | Effect |
|---|---|---|
| `!t` / `!transcribe` / `!transcription` (as a reply to a voice note) | any chat | transcribe that note on demand (bypasses auto-setting and coordination) |
| `!t` / `!transcribe` / `!transcription` | any chat | show global / chat / effective state (and delivery mode) |
| `!t` / `!transcribe` / `!transcription on\|off\|default\|reset` | any chat | set or clear per-chat override |
| `!t` / `!transcribe` / `!transcription global on\|off` | any chat | set global default |
| `!tchats [N [on\|off\|default\|reset]]` | self chat only | list up to 10 recent chats with a 5-minute numbered snapshot; pass `N` (or reply with a bare `1..10`, `wat-8n1`) to toggle or set a chat's override |
| `!status` | self chat only | status, incl. web UI URLs `http://ip:port/` |
| `!password [new]` | self chat only | set the UI password (min 4 characters, matching `web.MinPasswordLen`; random if omitted); a typed password's message is deleted for everyone |
| `!reset` then `!reset confirm` (60 s) | self chat only | unlink, erase `config.json`, `chats.json`, `transcripts.json`, and `wifi.json`, restart |
| `!help` | self chat only | list commands |
| `!probe` (as a reply to a voice note, only with `WAT_EXPERIMENTS=1`) | any chat | M2 coordination probe |

Command matching and scoping (`wat-op7`, `wat-3eo`):

- **Unambiguous prefix matching**: any unique prefix of a command name or alias
  dispatches it (exact match always wins over prefixes); an ambiguous prefix
  replies with the matching candidate names.
- **Self-chat scoping**: only `!t` / `!transcribe` / `!transcription` (and
  `!probe` when enabled) work outside the self-chat. All other commands are
  available only in the self-chat ("Message yourself" or a single-member
  group); typing a self-chat command in a shared chat is ignored silently.
- **Unknown `!commands`**: in the self-chat, an unrecognised `!word` replies
  with `!help`; outside the self-chat it is ignored silently so normal chat
  messages starting with `!` never trigger bot noise.
- Bot replies never start with `!`, so the bot cannot trigger itself.

### Per-chat settings and LID

WhatsApp addresses a 1:1 chat either by phone number (`…@s.whatsapp.net`) or
by LID (`…@lid`). An override is written under both forms when the
alternate one is known (`MessageSource.SenderAlt/RecipientAlt`); the web UI
groups keys of the same chat into one row (`wa.CanonicalChat`).

## 4. Transcription

- Providers: OpenAI and OpenRouter through the OpenAI-compatible multipart
  `POST {base}/audio/transcriptions`; Gemini through
  `models/{model}:generateContent` with inline base64 audio.
- Defaults: OpenAI `gpt-4o-mini-transcribe` (+ `gpt-4o-mini` for
  translation); OpenRouter `openai/whisper-large-v3` (+ `openai/gpt-4o-mini`);
  Gemini `gemini-flash-latest` (one call does everything).
- Settings precedence: `WAT_*` env > `config.json` > provider defaults,
  resolved again for every voice note (UI changes apply immediately).
- Translation (`keep_languages`, `translate_to`):
  - OpenAI/OpenRouter: transcription, then one chat call returning
    `{"language","translation"}`. Skipped when the transcription API already
    reported a kept language (`whisper-1` with `verbose_json`).
  - Gemini: one call with a JSON response schema
    `{language, transcript, translation}`.
  - The result is always re-checked against the settings: a translation of a
    kept language is dropped; a failed translation still posts the
    transcript.
  - Reply format: `🎤 [de→it] <translation>` + blank line + `🗣 <original>`.
- Limits: one job at a time, 8 waiting (more → `ErrBusy`, logged), 15 MB of
  audio, default timeout 120 s. The API key is masked in every error.

## 5. Web UI

- Routes:
  - public / setup / auth: `/healthz`, `/setup`, `/restore` (unauthenticated
    backup restore while no password is set), `/login`, `/logout`,
    `POST /reset` (unauthenticated reset when unpaired);
  - status & pairing: `/` status (incl. discovered LAN peers), `/api/status`
    (JSON polled by the pairing page), `/whatsapp` pairing/unlink
    (`/whatsapp/qr.svg`, `/whatsapp/qr`, `/whatsapp/phone`, `/whatsapp/unlink`);
  - transcription: `/transcription` settings + delivery modes (`chat`, `self`,
    `local`) + overridden chats & up to 10 recent default chats (`chats.json`)
    + Recent transcriptions card (`transcripts.json`), `POST /transcription/chat`,
    `POST /transcription/recent/clear`;
  - network: `/network` (interfaces, WiFi scan/saved networks, AP policy,
    discovered LAN peers, public URL when unmanaged),
    `POST /network/{scan,connect,forget,policy,public-url}`;
  - logs: `/logs`, `/logs.txt`, `/logs/live`, `POST /logs/level`;
  - system: `/system`, `POST /system/{password,language,reset}`, backup &
    restore (`GET /system/backup`, `POST /system/restore`), binary updates
    (`POST /system/update/{check,install,rollback,settings}`), image updates
    (`POST /system/image/{check,install,rollback}`), and eMMC flash install
    (`POST /system/flash/install`).
- Listens on `-listen` / `WAT_LISTEN` (default `:80`, empty disables). A
  failure to bind is logged and does not stop transcription.
- Pairing: QR rendered server-side as SVG (rotates every ~20 s; the page
  polls `/api/status` and reloads on change) or "link with phone number"
  (8-character code, `whatsmeow.PairPhone`). Pairing attempts repeat forever.
- Security model:
  - first visit: every page leads to `/setup` until a password exists (or a
    backup is restored via `POST /restore`); `MinPasswordLen = 4` (matching
    `!password`);
  - bcrypt hash in `config.json`; sessions are random 256-bit tokens in an
    HttpOnly + SameSite=Strict cookie, 30 days, kept in memory and bound to
    the password hash (any change, including `!password`, logs everybody
    out);
  - failed logins serialised with a 1 s delay;
  - POSTs with a foreign `Origin`/`Referer` are refused (403);
  - **the login page can erase the device, but only while nothing is paired.**
    Losing the password *and* the phone left no way in at all: `!password`
    and `!reset` need the chat, the UI needs the password. `POST /reset`
    (unauthenticated) closes that hole and is deliberately narrow: it is
    offered and accepted only when the device is not linked (`WA.Paired()`,
    read from the session store, so it does not depend on WhatsApp being
    reachable), it requires the typed `RESET` like the authenticated one, it
    is logged at WARN, and it does what `!reset` does. On a *linked* device
    the page does not render it and the route answers "send !password or
    !reset in your own chat", so nobody on the LAN can erase a working
    device; every lockout ends unlinked (an unlink, a reset from the phone or
    a lost phone all leave the device unpaired), which is exactly the state
    that opens the door;
  - CSP `default-src 'self'`, no inline scripts, no framing;
  - the API key is write-only (never rendered back).

## 6. Multi-transcriber coordination

Problem: two people in the same chat both run a transcriber → every voice
note is transcribed twice. Constraint: no visible "bot chatter".

Idea: messages are end-to-end encrypted, so extra protobuf fields reach the
other side untouched, and official clients ignore what they do not render.

- **Tag**: every transcription reply carries
  `ContextInfo.conversionSource = "wat/1"`. Peers recognise it and skip that
  voice note. Legacy Megachat replies (`🎤 Trascrizione:` prefix quoting a
  voice note) are recognised too, so a mixed deployment does not duplicate.
- **Claim**: an *empty reaction* on the voice note with
  `groupingKey = "wat/claim/1"` — "remove my reaction" when there is none,
  so nothing is rendered.

Algorithm (`internal/coord`), per voice note, state keyed by `chat|voiceID`
and kept 10 minutes:

1. `rank(jid) = first 8 bytes of sha256(voiceID + "|" + jid.User)` as uint64;
   lower wins. The phone-number JID is used when known (LIDs differ per
   account).
2. Delay: 0 if the owner sent the note, otherwise `1 s + rank(self) % 3 s`.
3. While waiting, a claim or a tagged transcription for the note → stand
   down.
4. Then claim (claim mode), wait a 1.5 s settle window; a claim from a peer
   with a lower rank in that window → stand down.
5. Transcribe; `Lease.StillMine()` just before posting drops the result if a
   lower-rank peer claimed meanwhile (crossing claims).
6. Standing down arms a watchdog of `45 s + note length`: if no tagged
   transcription appears, this instance takes over (claim, no delay).

`!t` bypasses the coordinator: the owner asked explicitly. Coordination is
also bypassed whenever the chat's effective delivery mode is `self` or `local`
(`wat-wnp`), because private/local transcripts never post to the shared chat.

**Modes**: claim mode is ON by default (`-coord-claims=true`) after M2 proved
V1 claims invisible and 20/20 reliable ([M2-results.md](experiments/M2-results.md)). Pass
`-coord-claims=false` (or `WAT_COORD_CLAIMS=0`) to fall back to observe-only
mode, which skips notes that already carry a tagged transcription without
sending claims. `!status` shows
`coordination: claim|observe-only, claims N, stood down N, took over N`.

## 7. Networking

`-network none|managed` (env `WAT_NETWORK`). Mode `none` is the default and
reports addresses only (Docker, dev machines). Mode `managed` runs as root and
drives everything itself.

Package layout (`internal/netmgr`):

| File / Package | Role |
|---|---|
| `netmgr.go` | `Manager` interface, `Status`, kinds/states, mode selection |
| `none.go` | mode none: groups `status.Addresses()` by interface |
| `sysfs.go` | interface discovery from `/sys/class/net` (`FS` seam) |
| `run.go` | `Runner`: `Run` and `Start` for external commands (2 KiB stderr tail in `execRunner.Start`, `wat-avv`) |
| `netops/` | pure-Go netlink/ioctl link & address ops (`AddrReplacePrimary`, nl80211 AP capability probe, `ReloadRegDB`, ARP probe) |
| `dhcpc/` | pure-Go DHCPv4 client + link-local fallback (no `udhcpc`/`arping`) |
| `apsrv/` | pure-Go setup-AP DHCPv4 (incl. option 114) + wildcard DNS server (no `dnsmasq`) |
| `ether.go` | ethernet: carrier, DHCP (`dhcpc`), link-local fallback |
| `store.go` | `/data/wifi.json` with PBKDF2-SHA1 PSKs (and open networks) + persisted `ap_policy`, atomic writes |
| `wpactrl.go` | pure-Go `wpa_supplicant` Unix control-socket client (no `wpa_cli`) |
| `wifi.go` | `wpa_supplicant` config, supervision, status/scan parsing, on-demand temporary `wpa_supplicant` for `Scan` (`wat-kz8`) |
| `provision.go` | idempotent first-boot WiFi import from `/boot/wat.txt` |
| `ap.go` | `hostapd` + pure-Go `apsrv` setup AP, setup key from `wat.txt`, nl80211 station count |
| `policy.go` | `next(state, inputs)` pure state machine |
| `linux.go` | managed mode: discovery, loop, `Manager` methods |
| `netwait.go` | `WaitNetwork` readiness gate (routable IPv4 + usable DNS resolver) before WhatsApp connects |
| `clock.go` | wait for a sane clock (`internal/sntp` + `adjtimex`) before WhatsApp connects |
| `mdns/` | in-binary mDNS responder (`mdns.go`, `serve.go`) + DNS-SD peer browser (`peer.go`, `wat-0sa`) |

Behaviour:

- **Ethernet**: the first poll after discovery always runs the up path,
  even when `/sys/class/net/<if>/carrier` reads 0, because an interface
  nobody has lifted reports no carrier and no later down→up transition
  would ever be seen (this is why the BeagleBone Black got no DHCP lease).
  Up brings the link up via pure-Go `netops` and runs `dhcpc` for 15 s (no
  `ip`, `udhcpc`, or `arping` binaries); no lease → an IPv4 link-local address
  from a MAC hash verified with pure-Go ARP probes (`netops`), retried on
  collision; DHCP is retried every 60 s and the link-local address is dropped
  on success. Leases are applied with `netops.AddrReplacePrimary` (a netlink
  no-op when the address is unchanged; stale addresses are removed only when
  the IP actually moves). Carrier **down** keeps the address and only stops
  DHCP (D16, `wat-f2z.9`): flushing it killed every established TCP socket on
  a carrier blip, and `LinkDownOnCarrierLoss` stays off by default so routing
  keeps working. `Ethernet.Flush` is the explicit teardown (leaving managed
  mode, handing the interface to another owner).
- **WiFi**: config in `/run/wat/wpa.conf`, SSIDs written as hex so no
  quoting bug is possible; supports both WPA-PSK (PBKDF2-SHA1 derived) and
  open networks (`key_mgmt=NONE`). `wpa_supplicant` is supervised and
  restarted when it dies, with a 2 KiB stderr tail captured in
  `execRunner.Start` (`wat-avv`) so early crashes show up in logs. Status and
  scans talk directly to the `wpa_supplicant` Unix control socket in pure Go
  (`wpactrl.go`, which requires `BR2_PACKAGE_WPA_SUPPLICANT_CTRL_IFACE=y` in
  Buildroot — no `wpa_cli`). When no client `wpa_supplicant` is running (e.g.
  idle/client-only adapter), `Scan` spawns a temporary `wpa_supplicant` on
  demand, collects `SCAN_RESULTS`, and tears it down (`wat-kz8`). AP-mode
  capability is probed directly over `nl80211` (no `iw`), and the user's
  `ap_policy` (`auto|always|never`) is persisted in `wifi.json`. Connect polls
  `STATUS` for `COMPLETED` (45 s) then runs `dhcpc`.
- **Setup AP**: `WA-Setup-XXXX` (WPA2, key from `setup_ap_key=` in the boot
  partition's `wat.txt`, fallback `wa-setup-<6 mac hex>`), `192.168.4.1/24`;
  `hostapd` handles the radio while pure-Go `apsrv` (no `dnsmasq`) answers
  every DNS name with the device address and hands out DHCP leases with option
  114 (captive portal URL). No routing to the LAN.
- **Captive portal**: while the AP runs, the OS connectivity-check paths
  (`/generate_204`, `/hotspot-detect.html`, …) and requests for a foreign
  `Host` answer `302 → http://192.168.4.1/`.
- **Policy** (`next`): states `off → connecting → connected | ap`. With
  `auto`, the AP runs while unpaired or while nothing else works (when the
  adapter supports AP mode); a failed client connect goes to the AP (unpaired
  / no ethernet) or back to `off` with a 5 min retry; an idle AP with saved
  networks goes back to client mode after 5 min when one of them is visible.
  `always`/`never` override.
- **mDNS & LAN peer discovery (`wat-0sa`)**: claims `wa.local` using RFC 6762
  §8.1 probing (3 probes × 250 ms before announcing); on conflict with a
  different host's address, increments `wa-2.local` … `wa-99.local` and falls
  back to a MAC-derived name (`wa-<6 mac hex>.local`) after `wa-99`. Answers
  `A` queries on every interface with that interface's IPv4 (TTL 120,
  cache-flush) for multicast queries and RFC 6762 §6.7 unicast/legacy
  one-shot replies. Own announcements echoed by multicast loopback or a LAN
  reflector are ignored as non-conflicts. Also advertises DNS-SD services
  (`_wat._tcp.local.` and `_http._tcp.local.`) and runs a 30 s peer browser
  (`mdns/peer.go`) so other `wa-transcriber` instances on the LAN appear on
  `/` and `/network`.
- **Clock & network gate**: on barebones images, pure-Go `internal/sntp`
  queries NTP and steps/slews the system clock without BusyBox `ntpd`. Before
  WhatsApp connects, `netmgr.WaitNetwork` waits for a routable IPv4 address
  and a usable resolver in `/etc/resolv.conf`, and `clock.go` waits until
  `now > buildTime` (embedded with `-X main.buildTime`) and, in managed mode,
  `adjtimex` reports `STA_UNSYNC` cleared (bounded at 2 minutes, logging a
  warning; `!status` and the Status page then show "clock not synced").
- **Reset**: `!reset` and the web factory reset call `Manager.Erase()`, which
  deletes `wifi.json`.

## 8. Storage

- `/data` (or `-data` / `WAT_DATA`):
  - `session.db` (+ `-wal`, `-shm`) — whatsmeow SQLite session store;
  - `config.json` (0600) — settings and password hash;
  - `wifi.json` (0600) — saved WiFi networks (PBKDF2 PSKs / open) and `ap_policy`;
  - `chats.json` — recently observed chats (friendly names, JIDs, LIDs; `wat-34s`);
  - `transcripts.json` — bounded recent transcription history (`wat-wnp`);
  - `/data/bin/` — M9 binary update slots (`state.json` + up to 3 binaries);
  - `/data/updates/` — transient `.part` downloads (pruned at boot) and image update state;
  - `/data/rollback/` — pre-update `config.json` + `session.db` snapshots.
- Image: read-only root; `/dev/shm`, `/tmp`, `/run`, `/var/log`, `/var/lib`,
  and `/var/lib/misc` on tmpfs; only `/data` is written (config/history
  changes + whatsmeow's small writes per message for its encryption state —
  unavoidable).

## 9. Packaging

- `make build | build-arm6 | build-arm7 | build-arm64 | build-amd64 | dist | test | vet | docker | sign-manifest | release | release-images | serialrun`.
- Local releases: `make release` (`tools/release-binary.sh`) builds, signs
  `manifest.json`, and publishes binary releases; `make release-images`
  (`tools/release-images.sh`) packages and publishes the 4 board OTA rootfs
  images (`beagle.img`, `cubie.img`, `rpi1.img`, `rpi2.img` — 160 MiB
  `rootfs.ext4`) alongside the signed manifest.
- Docker: static binary + CA certificates + tzdata on `scratch`, multi-arch
  through `--platform=$BUILDPLATFORM` cross-compilation.
- Images: barebones Buildroot (D19), one board config per target (`rpi1`,
  `rpi2`, `bbb`, `cubie`), shared userspace (`os/`).

## 10. Memory budget

`GOMEMLIMIT` defaults to a quarter of RAM clamped to 32–256 MB (soft limit).
History sync is reduced to the minimum at pairing and its blobs are never
downloaded (`ManualHistorySyncDownload`), which keeps pairing light on
128 MB boards.

## 11. Updates and internal flash (M9, M10, M11 — boards only)

Scope: binary updates (M9, D17), A/B OS rootfs updates (M10, D18), and SD-to-eMMC
installation (M11). Docker is explicitly out — the container image is `scratch`
and `/wa-transcriber` is immutable, so there `-update-dir` is unset (the feature
is off) and the UI says "pull the image".

```text
/usr/bin/wa-transcriber          factory binary, read-only rootfs, the bootstrap
/data/bin/state.json             slots + try counter + last failure
/data/bin/wa-transcriber-<ver>   at most three files: active, previous, pending
/data/updates/*.part             transient download, deleted at boot
/data/rollback/<ver>/            config.json + session.db snapshot before a first start
```

In init mode (D19), the kernel starts the *factory* binary as PID 1 and
`initDefaults` (`cmd/wa-transcriber/initmode.go`) enables `-update-dir /data/bin`
and `-bootstrap /usr/bin/wa-transcriber` automatically. After `boot.Setup`
mounts `/data`, `main` runs the bootstrap gate (`-update-dir`, empty = feature
off; `-version` and `-healthcheck` skip it):

1. `pending` present and its hash matches → promote (`previous = active`,
   `active = pending`, delete the file of the slot that fell out of the
   window), `tries = 0`, `verified = false`, then exec it.
2. else `active` → if its hash fails or `tries > 3`, roll back to `previous`
   (and restore the `/data/rollback` snapshot), record `last_failure`, exec
   that; otherwise `tries++` and exec it. A verified `active` is never
   counted.
3. else run the factory binary (fresh card, wiped `/data`, bottom of a
   rollback).

A newer factory binary (card reflashed, `/data` kept) wins over an older
active one, so a flash is always an upgrade; the reverse is never a silent
downgrade. Restart is `syscall.Exec(<bootstrap path>)`, the same mechanism as
`!reset` (D11) — not `os.Executable()`, which would be the `/data` file and
skip the gate (and as PID 1, exiting would panic the kernel instead of
restarting).
Exec of a non-executable or wrong-arch file fails *in the old process*, so
that case falls back without a single crash.

Health: the running process sets `verified` and resets `tries` after 60 s of
uptime, not at start, so a process that dies immediately still trips the gate.
A version that starts but misbehaves (WhatsApp refuses the migrated
`session.db`) is reverted by hand from the UI.

`session.db` moves with the binary: whatsmeow migrates it on first start and
an older version may refuse the newer schema, so the outgoing binary copies
`config.json` + `session.db` to `/data/rollback/<version>/` before the first
exec of a new one, and a rollback restores it (losing what arrived in
between).

Trust chain: `manifest.json` from
`github.com/emdioh/wa-transcriber/releases/latest/download/` (a CDN GET, no
API rate limit, no token) plus `manifest.json.ed25519`, a detached ed25519
signature whose public key is embedded with `-X main.updatePubKey` and kept
in `release/update-pubkey.txt`; the private key never leaves the owner's
machine (`tools/wat-sign`). Then: sha256 of the binary, `EM_*` match for the
running arch, size cap, free space for one more binary. An unsigned or
unverifiable manifest is refused. Files are written `.part` → fsync →
rename → fsync dir → `state.json` (the `config.json` scheme, D9), so no state
can ever point at a partial file.

Retention: exactly three slots and at most three files; unreferenced
binaries and `.part` leftovers are pruned at boot.

Checks: manual (System page button, 1 h cache in memory and on disk) plus an
opt-in daily check (`update_check`), never in setup/AP mode; `update_auto`
installs and restarts without asking, still behind the health gate and only
when nothing is queued or transcribing. With both halves present the timer
looks at the **image first**: a release image carries its own binary, so
installing it is one download and one reboot instead of a binary update that
the image would replace a minute later. An image the card cannot take (old
layout, or a manifest needing a newer one) is reported once and the binary
path runs instead.

**The OS image is a separate mechanism (M10, D18)**: two root slots, the
boot partition chooses, `/data` is untouched, and a userspace try counter in
`/data` flips the boot file back after three unconfirmed starts (the separate
U-Boot bootcounter `wat-kfd.6` was dropped). The card layout is p1 boot (FAT),
p2 root A, p3 root B, p4 data; both roots are ext4 of the same size (160 MiB,
labels `wat-root-a`/`wat-root-b`), root B is empty in a fresh image, and data
is created on first boot by `internal/boot/disk.go` + `internal/part`. OTA
release images (`beagle.img`, `cubie.img`, `rpi1.img`, `rpi2.img`) are the raw
160 MiB `rootfs.ext4` filesystems written directly into the inactive root slot
(never a full SD image). The boot file (`extlinux.conf` on BBB/Cubieboard 1,
`cmdline.txt` on Pi 1/2) names the slot by device path (`root=/dev/mmcblk0p2`
for the first boot), computed from the running root so it works on SD and eMMC
alike. The two share the manifest, the signature and the health timer, nothing
else: the binary update is a file on `/data`, the image update is a block
device. M11 adds the install of the whole card to the BeagleBone Black's eMMC
(Cubieboard 1 has raw NAND flash rather than eMMC, so `internal/flash` applies
to the BBB eMMC only), which is the same layout written from one device to
another instead of over the network.

**Install to the internal storage (M11).** `wa-transcriber -flash /dev/mmcblk1`
(confirmed with `-flash-confirm /dev/mmcblk1`, the full device path or its
bare name — what the refusal prints is exactly what to type) and the System
page's "Internal storage" card behind the same typed name do the same thing,
and they need no network: the card *is* the image. The target is found by
rule, never by guess — the parent disk of `/sys/class/block/*` whose
`device/type` is `MMC`, that is not the disk the running root came from
(matched by device number, as `FindSlots` does) and that covers the bytes to
be written. The type is the primary discriminator; the `removable` flag is
not, because on the BeagleBone Black both the SD slot and the eMMC report
`removable=0` (only `device/type` = `MMC` plus "not the running disk" tells
them apart there), so it is only printed in the refusal line. Zero candidates
is "no internal storage" (Pi 1/2 and Cubieboard 1, whose onboard flash is raw
NAND rather than MMC), two or more is a refusal that lists what was seen, and a
device the owner names has to pass the same checks.
What is copied is the MBR and the three system partitions — p1 boot
(MLO/U-Boot, kernel, boot file, `wat.txt`), p2 root A, p3 root B — each at the
offset it already has, because the partition table is copied with them; DATA
is *not* cloned (it is created on the new disk by `internal/boot/disk.go` as on
a fresh card and populated by `internal/boot/migrate.go` from what the install
staged), and nothing after p3 is written, so a ~400 MB card fits a 4 GB eMMC. Every region is hashed while it is read and
again as it is written, the write is fsynced, and then the destination is read
back and both sides re-hashed before anything says "remove the card and
reboot": a read-back that differs is the one check that separates "the
internal storage holds a copy" from "it will boot", and an eMMC that silently
wrote different bytes would only be found at the next power on otherwise. No
success is reported for a partial copy: a cancelled or failed clone names the
region that was not written, leaves the card untouched and the target
half-written — not bootable yet — and running it again completes it, since
every byte is a copy. The card is also the recovery path: the AM335x ROM boots
from the SD card when one is inserted, so the device keeps working whatever
state the eMMC is in.

Last, the session is *staged on the target's* boot partition (p1, just
cloned), not named by device: the install mounts `<target>p1` read-write,
copies the files that make the
device itself — `config.json`, `session.db` with `-wal`/`-shm`, `wifi.json` —
into `<boot>/wat-migrate.d/`, each through a temp name, fsync and rename, and
only then writes `wat-migrate` atomically beside them: one `file` line per
staged file. This is the fix for the one thing the first design got wrong: the
first boot from the eMMC is the one *after* the owner removed the card, and
then the card's DATA partition the old marker named (`from /dev/mmcblk0p4`)
does not exist, so the marker sat there forever and the device booted
unpaired.

Four things this had to learn on the board, each now pinned by a test:

- the clone copies the card's **boot file verbatim**, and that file names the
  root by device path (`root=/dev/mmcblk0p2`). Booted from the eMMC the same
  partition is `/dev/mmcblk1p2`, so the kernel found no root, panicked before
  userspace ran, and the board had neither network nor USB console — the one
  failure that looks like a dead board. The install now rewrites `root=` in
  the target's boot file (disk name only, partition number kept, rest of the
  file byte-identical, temp name + rename) before writing the marker, and
  reports the token it wrote;

- the kernel still holds the target's **old** partition table after the clone,
  so `<target>p1` is unmountable (`EINVAL`) until `part.RereadTable`
  (`BLKRRPART` ioctl, replacing the removed `partx -u`) makes the kernel
  re-read it — hence the re-read seam, best effort, before the mount;
- the temp name of a staged file must be legal on **VFAT**:
  `.staging:config.json` failed with EINVAL and staged nothing, so the prefix
  is `wat-staging-`;
- the staging mount is remounted read-only and then **detached** with
  `unmount(2)`; a remount alone left `<target>p1` mounted, the next install
  then refused (it must not write under a live mount), and the FAT stayed
  writable for no reason. The remount call also passes its arguments in the
  documented `(dir, "", "remount,ro")` form.

Every step — clone per region, read-back, table re-read, mount, each file with
its size and duration, marker, unmount — goes through `Request.Logf`, which is
how a serial console shows where an install is; the `-flash` mode wires it to
the console logger at INFO.

**The install is not tied to the page that starts it.** The System page's
button is an ordinary POST, and the first version ran the clone inside that
request: on a phone, the screen turning off (or any reload) cancelled the
request context and the copy stopped halfway, with the page gone and nothing
on screen to say so. The handler now runs the install on
`context.WithoutCancel(r.Context())` with the 30-minute bound, so losing the
browser cannot leave a half-written internal storage; the service keeps the
last progress (`ProgressDone`/`ProgressTotal`, updated per chunk, the copy
being the first half of the total and the read-back the second) and the
outcome (`Done`/`DoneAt`), and `Status` reports them, so a page loaded in the
middle of an install shows "copying · 192 MB of 412 MB · 47 %" or "checking
the copy", and one loaded afterwards shows the timestamp and what to do next.
While an install runs the card marks itself `data-flash="busy"` and `app.js`
reloads the page every 5 s, which is the whole polling mechanism — no new
endpoint, and the log still has every 16 MB line. Same reasoning as the
`!reset` re-exec: a long operation belongs to the device, not to a connection.

Two edge cases pinned by tests in `internal/boot/migrate.go`:

- **`/data` may already be mounted** on re-exec, so `internal/boot/disk.go`
  checks `/proc/self/mountinfo` before attempting to mount or run `e2fsck`;
- the **marker is removed after `/boot` is remounted writable**, not before:
  cleanup remounts `/boot` rw, removes the marker and staged files, checks each
  removal, remounts ro, and logs what happened.

The free space on the FAT is checked with statfs before the first
byte, with the cluster rounding; if the files do not fit, the clone is still
finished and reported as written and verified, and the message says the
session could not be staged (needs N, M free) and that the device will boot
unpaired with its pairing left on the card. The `from <device>` line is still
written and still read, for a board whose first boot happens with the card
inserted, but nothing depends on it. On the first start from the eMMC, after
`internal/boot/disk.go` has created and mounted the new DATA,
`internal/boot/migrate.go` copies each listed file from `/boot/wat-migrate.d/`
(falling back to the `from` device for a file that is not staged) to a temp
name in `/data`, fsyncs and renames it, and deletes the marker only when all of
them are in; then it deletes `wat-migrate.d` with `/boot` writable for a moment
(if that remount fails the copy already stands and the leftovers are a few kB).
A power cut at any point leaves the marker in place and the next boot copies
everything again onto identical files, and no source is ever written. Without
the marker the device boots unpaired, which is the only cost of an interrupted
migration and not of an interrupted clone.

## 12. Init mode and barebones appliance (D19)

All four board images ship a **barebones Buildroot appliance** (`BR2_INIT_NONE=y`,
`BR2_SYSTEM_BIN_SH_NONE=y`, `BR2_ROOTFS_DEVICE_CREATION_DYNAMIC_DEVTMPFS=y`,
`# BR2_PACKAGE_BUSYBOX is not set`, `BR2_PACKAGE_WPA_SUPPLICANT_CTRL_IFACE=y`)
where the bootloader starts the transcriber directly as PID 1:

```
append root=/dev/mmcblk0p2 … init=/usr/bin/wa-transcriber
```

BusyBox, `/bin/sh`, `/etc/inittab`, `/etc/init.d/*`, `getty`, `kmod`, `mdev`,
`util-linux`, `dnsmasq`, `iw`, and `wpa_cli` are stripped from every image.
The read-only rootfs contains only `/usr/bin/wa-transcriber`, `e2fsprogs`
(`mkfs.ext4`, `e2fsck`), `wpa_supplicant` (with `ctrl_interface` enabled for
pure-Go `wpactrl.go`), `hostapd`, WiFi firmware blobs,
`wireless-regdb`, and CA certificates. All WiFi and hardware watchdog drivers
are compiled built-in (`=y`) in `os/board/common/linux.fragment` alongside
`CONFIG_FW_LOADER=y`, so the kernel probes hardware and loads firmware from
`/lib/firmware` without `modprobe` or `mdev`.

Everything the legacy boot scripts did is performed in pure Go by `internal/boot`
before the rest of the program starts, in this order:

| Step | Implementation | Why the order |
|---|---|---|
| `mount /proc`, `/sys`, `/dev`, `/dev/pts`, `/dev/shm` and the tmpfs set (`/tmp`, `/run`, `/var/log`, `/var/lib`, `/var/lib/misc`) | `mount(2)` syscalls (`pseudoMounts`) | the memory size, sysfs walks, block nodes, and `/tmp` (where `/etc/resolv.conf` symlinks) must exist first |
| Bring up `lo` | `SIOCSIFFLAGS` ioctl (`ifUp`) | local health checks on `127.0.0.1` require loopback up |
| `/boot` = p1 of the running root's disk, vfat, `ro` | `mount(2)` (`mountBoot`) | must be mounted before reading `wat.txt` (`hostname=`, `leds=`, `console=`, setup AP key) and image updates |
| `setHostname` from `hostname=` in `wat.txt` (fallback `/etc/hostname`) | `sethostname(2)` | applies installer-configured hostname before network/mDNS start |
| `configureLEDs` from `leds=` in `wat.txt` (`wat-dlu`) | `/sys/class/leds/*/trigger` + `brightness` | lets users turn board status LEDs off (`leds=off`) early in boot |
| Built-in driver check & hotplug hook | `loadModules` + `registerHotplug` | no-op when watchdog and WiFi drivers are built-in (`=y`); fallback `modprobe` only if present |
| `reloadRegDB` + `coldplugUSB` / `reprobeUnboundUSB` (`wat-jrv`) | `netops.ReloadRegDB` + `/sys/bus/usb/drivers_probe` | built-in WiFi drivers (`rt2800usb`, `mt76x2u`, `rtl8xxxu`) probe before the rootfs is mounted, so `firmware`/`regulatory.db` fail at kernel init; re-loading regdb and writing unbound USB interfaces to `drivers_probe` brings `wlan0` up once `/` is mounted |
| Opt-in built-in diagnostic console (`console=` in `wat.txt`) | pure-Go line console on UART / `tty1` / USB CDC-ACM configfs (`ttyGS0`) | started before `/data` so a board with a broken data partition is still inspectable; provides read-only commands (`help`, `uptime`, `mem`, `mounts`, `ip`, `ps`) plus `reboot` with no shell and no arbitrary exec |
| `/data` = partition labelled `DATA` from p4 up, created via pure-Go MBR + `BLKPG` (`internal/part`) and formatted with `mkfs.ext4` on first boot, plus `/boot/wat-migrate` eMMC migration | `internal/boot/disk.go` + `internal/boot/migrate.go` + `internal/part` | the session and settings live there, and the boot gate re-execs a binary from it |

Once running, `internal/boot/hdmi.go` (`wat-n1e`) also prints a compact web-UI
URL banner to `/dev/tty1` (HDMI framebuffer console) whenever addresses change
and reprints pairing QRs cleanly so a headless board plugged into a TV/monitor
is immediately usable without a serial cable or mDNS.

The safety rules survive the move to pure Go: an existing `DATA` filesystem is
never touched, a partition carrying an unknown filesystem is left alone (the
device runs without `/data` rather than formatting a stranger), and the two
root slots (`p2`, `p3`) are never candidates whatever their label. `blkid` is
not needed: the label and filesystem kind are read straight from the superblock
bytes.

Board defaults live in `initDefaults` (`cmd/wa-transcriber/initmode.go`), and
the kernel command line overrides any of them with `wat.<flag>=<value>`
(`wat.network=none` is useful on a bench). PID 1 alone does not switch init
mode on — a container has PID 1 too — the kernel command line must name the
binary as `init=`.

Two things follow from being PID 1:

- **A failed setup logs and reboots cleanly.** On a barebones image (no
  `/sbin/init`), `initFallback` hands off straight to `boot.Crash`, which writes
  the reason to `/dev/kmsg` (visible on serial and HDMI) and triggers
  `reboot(2)` — or blocks with the watchdog unpetted if reboot is refused, so
  the hardware resets within ~20 s either way. (On older images that still carry
  `/sbin/init`, `initFallback` execs it.)
- **Exit is a kernel panic.** Unhandled errors or panics in `main` call
  `boot.Crash` rather than exiting PID 1.
- **Every child process is ours to reap.** `wpa_supplicant` and `hostapd` can
  leave reparented children behind; `internal/proc` records every PID the
  program starts and sweeps zombies every second without stealing exit statuses
  from `os/exec` (`proc.Run`, `proc.Start`/`proc.Wait`, `proc.CombinedOutput`).
