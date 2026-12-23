# wa-transcriber

A small static binary that links to your WhatsApp account as a companion
device and transcribes voice notes. Built for headless boards (Raspberry Pi
1/Zero, Raspberry Pi 2/3, BeagleBone Black, Cubieboard 1) and Docker.

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): architecture and the decisions behind it
- [docs/STATUS.md](docs/STATUS.md): what is done and verified, known limitations
- [docs/PLAN.md](docs/PLAN.md): remaining milestones, step by step, with exit criteria

Status: milestones 1–4, 5 (code), 6 (images for all four boards), 7 (CI,
releases, multi-arch image and amd64 container flow), 8 (code), 9–10 (signed
binary and A/B OS image updates), 11 (BeagleBone Black eMMC install verified),
and 12 (barebones PID 1 appliance verified booting on Pi 1, Cubieboard 1, and
BeagleBone Black) — including M2 invisible coordination signals verified on real
phones and M3b claims enabled by default. See [STATUS.md](docs/STATUS.md).

## Build

Requires Go 1.26 (downloaded automatically by the `go` command if older).

```bash
make build        # ./wa-transcriber for this machine
make dist         # dist/: linux armv6, armv7, arm64, amd64
make test
```

Individual cross-build targets:

- `make build-arm6` — `dist/wa-transcriber-linux-armv6` (Raspberry Pi 1/Zero)
- `make build-arm7` — `dist/wa-transcriber-linux-armv7` (Raspberry Pi 2/3, BeagleBone Black, Cubieboard 1)
- `make build-arm64` — `dist/wa-transcriber-linux-arm64`
- `make build-amd64` — `dist/wa-transcriber-linux-amd64`

Board images and signed releases:

```bash
make -C os <board>                        # rpi1, rpi2, bbb, or cubie
make release KEY=$HOME/wat-update.key     # signed binary release (auto-bumps patch tag)
make release-images KEY=$HOME/wat-update.key  # full signed OS images + binaries release
```

## Run

```bash
./wa-transcriber -data ./data
```

Open the web UI (`http://<device>/`, or `-listen :8080` on a dev machine),
choose a password (minimum **4 characters**; WPA2 WiFi passphrases stay 8–63
characters) and link WhatsApp from the WhatsApp page. A QR code is also
printed in the terminal — and on boards with HDMI attached, the device prints
a web UI URL banner on `/dev/tty1` whenever networking or IP addresses change
and reprints the current URLs alongside every pairing QR refresh: WhatsApp →
Settings → Linked devices → Link a device. To pair with a code instead (no
camera needed):

```bash
./wa-transcriber -data ./data -pair-phone +393331234567
```

Docker:

```bash
docker build -t wa-transcriber .
docker run -d --restart unless-stopped -p 8080:8080 -v wa-data:/data wa-transcriber
```

With Podman use `podman build --format docker`: the default OCI format drops
the `HEALTHCHECK` instruction (Docker uses the docker format and keeps it).

or the published image, built for amd64, arm64 and armv7:

```bash
docker run -d --restart unless-stopped -p 8080:8080 \
  -v wa-data:/data ghcr.io/emdioh/wa-transcriber
```

The container runs as uid 65532 and listens on `:8080` (a non-root process
cannot bind `:80`). A fresh named volume gets the right ownership; for a bind
mount run `sudo chown -R 65532:65532 <dir>` first. A volume first created by
an older image that ran as root stays root-owned, and Docker never fixes it:
the container then refuses to start with `data directory /data is not
writable`. Recreate the volume (loses the pairing) or fix it once:

```bash
docker run --rm -v wa-data:/data busybox chown -R 65532:65532 /data
```

`docker inspect` shows the health status: the
image probes `GET /healthz` with `-healthcheck`, which works without a
session and also while the setup access point runs.

On Docker the network manager stays off (`WAT_NETWORK=none`), so the device
cannot discover the address clients use. Set it on the Network page ("Address
people use to reach this UI", stored as top-level `public_url` in
`config.json`) and `!status` lists it first. It must start with `http://` or
`https://`.

| Flag | Env | Default |
|---|---|---|
| `-data` | `WAT_DATA` | `/data` |
| `-pair-phone` | `WAT_PAIR_PHONE` | (QR) |
| `-log-level` | `WAT_LOG_LEVEL` | `info` |
| `-listen` | `WAT_LISTEN` | `:80` (empty: no web UI) |
| `-watchdog` | `WAT_WATCHDOG` | empty (disabled); the images pass `/dev/watchdog` |
| `-coord-claims` | `WAT_COORD_CLAIMS` | on (`true`); see [Multi-transcriber](#multi-transcriber) |
| `-version` | — | print the version and exit |
| `-healthcheck` | — | probe the local UI and exit 0/1 (used by the image's `HEALTHCHECK`) |
| `-network` | `WAT_NETWORK` | `none` (`managed` on the image) |
| `-init` | — | run as the machine's PID 1 init (D19; also auto-detected from `init=...` on `/proc/cmdline`) |
| `-update-dir` | `WAT_UPDATE_DIR` | empty (disabled); the images pass `/data/bin` |
| `-update-url` | `WAT_UPDATE_URL` | `https://github.com/emdioh/wa-transcriber/releases/latest/download/manifest.json` |
| `-image-update` | `WAT_IMAGE_UPDATE` | empty (disabled); the images pass `/data` |
| `-image-layout` | `WAT_IMAGE_LAYOUT` | `/etc/wat/image.json` |
| `-bootstrap` | `WAT_BOOTSTRAP` | empty (re-exec self); the images pass `/usr/bin/wa-transcriber` |
| `-flash` | — | install this SD card onto internal storage (BeagleBone Black eMMC) and exit |
| `-flash-confirm` | — | device name confirming `-flash` (prevents accidental writes) |
| `-flash-boot` | — | `/boot` (boot partition used for the `-flash` migration marker) |

## Flashing an SD card

Images for the Raspberry Pi 1/Zero, Raspberry Pi 2/3, BeagleBone Black and
Cubieboard 1 are built with Buildroot ([os/README.md](os/README.md)):

```bash
make -C os check          # validates the build tree, a few seconds
make -C os rpi1           # os/_output/rpi1/images/sdcard.img
make -C os rpi2           # os/_output/rpi2/images/sdcard.img
make -C os bbb            # os/_output/bbb/images/sdcard.img
make -C os cubie          # os/_output/cubie/images/sdcard.img
sudo dd if=os/_output/rpi2/images/sdcard.img of=/dev/sdX bs=4M conv=fsync status=progress
```

Before ejecting, edit `wat.txt` on the small FAT partition:

- `setup_ap_key`: WPA2 passphrase (8–63 characters) for `WA-Setup-XXXX`
- `country`: ISO 3166-1 alpha-2 WiFi regulatory domain (e.g. `IT`)
- `wifi_ssid` / `wifi_passphrase`: optional pre-provisioned WiFi network (set empty `wifi_passphrase=` for an open network)
- `hostname`: mDNS name `<hostname>.local` (default `wa`)
- `leds=on`: software-controlled board LEDs are turned **off** by default; set `leds=on` to keep them enabled
- `console`: barebones PID 1 **read-only diagnostic line console** (`wat> ` prompt with `help`, `uptime`, `mem`, `mounts`, `ip`, `ps`, `reboot` — there is no BusyBox, no `/bin/sh`, and no login shell). The images ship `console=all` (serial + USB + HDMI); set `console=off` to disable it completely (see [os/README.md](os/README.md#diagnostic-console))

The boot partition is mounted read-only at `/boot` and `wat.txt` is read at
boot. First boot: the board publishes `WA-Setup-XXXX`, a phone joins it and
the captive portal opens the web UI; then link WhatsApp and add your home
WiFi. The root filesystem is read-only and `/data` (partition 4) is created on
first boot, so power cuts are safe. Reflashing erases `/data`: back up
`session.db*` and `config.json` first (without the session you must pair
again).

Internal-storage installation (`-flash` or the **System** page card) applies
to the **BeagleBone Black eMMC** only — the Cubieboard 1 has raw NAND and the
Raspberry Pi 1/2 have no internal flash.

## Updates

The Buildroot board images (Raspberry Pi 1, Raspberry Pi 2, BeagleBone Black
and Cubieboard 1) update themselves from the web UI's **System** page, using
GitHub releases with no account or token:

- **Software** (binary updates): checks the release manifest, downloads the
  static binary into `/data/bin`, verifies its size, SHA-256 and ELF header,
  and restarts into it. Automatic daily checks and unattended installs can be
  toggled on the same card (never while the setup access point is running or
  a voice note is queued/transcribing); manual rollback restores the previous
  binary along with the pre-update settings and WhatsApp session snapshot.
- **System image** (A/B OS image updates): uses the same manifest for the
  board's **160 MiB `rootfs.ext4`** slot image (`beagle.img`, `cubie.img`,
  `rpi1.img`, `rpi2.img` — not `sdcard.img`), writes it to the *inactive* root
  slot, reads it back to verify SHA-256, switches the boot file and reboots.
  `/data` (settings, WhatsApp session, saved WiFi networks) is untouched, so
  the device stays paired and rolling back to the other slot loses no
  messages. When an automatic check sees both, it prefers the board image (one
  download, one reboot).
- **Retention and rollback**: `/data/bin` only ever keeps current + previous
  (+ a staged next download) and prunes older files automatically; OS updates
  keep the two A/B root slots. A new binary or switched root slot must stay
  up for 60 s to confirm; after **3 unconfirmed starts** the device
  automatically rolls back to the previous binary or slot.

Every release manifest must be signed with the offline Ed25519 key or devices
refuse it (the public key compiled into the binary lives in
[release/update-pubkey.txt](release/update-pubkey.txt)). Releases can be built,
signed and published directly from a maintainer machine — GitHub Actions skips
overwriting any release that already carries `manifest.json.ed25519`:

```bash
# Build, sign and publish a binary release (tools/release-binary.sh)
make release KEY=$HOME/wat-update.key

# Build board images, stage 160 MiB rootfs.ext4 assets, sign and publish (tools/release-images.sh)
make release-images KEY=$HOME/wat-update.key

# Or sign the manifest of an already-published CI release
make sign-manifest VERSION=v0.2.0 KEY=$HOME/wat-update.key
```

See [docs/image-release.md](docs/image-release.md) for the full release and
board-image publishing procedure.

The update directory (`-update-dir /data/bin`, `-bootstrap`) and A/B slots
(`-image-update /data`, `/etc/wat/image.json`) are wired only in the
Buildroot board images — Docker containers and local dev builds do not enable
them and are unaffected.

## Network

With `-network managed` the binary owns the network interfaces (the image
uses this; Docker and dev machines keep `none`):

- **Ethernet**: DHCP, or a link-local address (169.254/16) when there is no
  DHCP server, so a direct cable to a laptop works.
- **WiFi**: networks saved from the Network page (or `wat.txt`), supporting
  both WPA2 (passphrase converted to the WPA PSK immediately and never stored)
  and open networks (`key_mgmt=NONE`). Clicking **Scan for networks** performs
  an on-demand scan, spawning a temporary `wpa_supplicant` when none is
  currently running (so scanning works even with no saved networks or while on
  Ethernet).
- **Setup access point**: `WA-Setup-XXXX` (WPA2) with a captive portal, so a
  phone that joins it lands on the web UI. The key comes from
  `setup_ap_key=` in `wat.txt` on the boot partition; without the file a
  fallback key `wa-setup-<6 hex>` derived from the MAC is used (a warning is
  logged). The AP policy (`auto`, `always`, or `never`) is persisted as
  `ap_policy` in `config.json`.
- **mDNS and LAN peer discovery**: advertises `<hostname>.local` (default
  `wa.local`) with RFC 6762 clash avoidance (`wa-2.local`, …, `wa-<mac4>.local`)
  and DNS-SD `_wat._tcp.local.` service discovery. Sibling wa-transcriber
  devices on the same LAN appear under **Other devices on this network** on
  both the Status and Network pages.
- `!reset` also forgets the saved WiFi networks.

## Multi-transcriber

When several people in a chat run wa-transcriber, each instance decides
whether to transcribe a voice note:

- every transcription reply carries an invisible tag (`ConversionSource = "wat/1"`),
  so peers skip a note that is already done;
- by default (`-coord-claims`, verified invisible and 20/20 reliable in
  [M2-results.md](docs/experiments/M2-results.md)), instances claim a note with
  an invisible empty reaction before transcribing, using a hash-based order and
  a watchdog that takes over if the claimer disappears.

Pass `-coord-claims=false` (or `WAT_COORD_CLAIMS=0`) to revert to observe-only
mode (no claims, only skip already-tagged replies).

## Transcription settings

Set them on the web UI's Transcription page, in `<data>/config.json` (read
at every voice note, no restart needed) or with environment variables, which
win over both, are never saved, and show as read-only in the UI:

```json
{
  "transcription": {
    "global": false,
    "delivery": "chat",
    "chat_delivery": {
      "1234567890@s.whatsapp.net": "self"
    },
    "provider": "openai",
    "api_key": "sk-...",
    "keep_languages": ["it", "en"],
    "translate_to": "it"
  }
}
```

| config.json | Env | Default |
|---|---|---|
| `delivery` | — | `chat` (also `self` for private self-chat, `local` for Web UI only) |
| `chat_delivery` | — | per-chat delivery override map (`chat` / `self` / `local`) |
| `provider` | `WAT_PROVIDER` | `openai` (also `openrouter`, `gemini`) |
| `api_key` | `WAT_API_KEY` | — required |
| `model` | `WAT_MODEL` | `gpt-4o-mini-transcribe` / `openai/whisper-large-v3` / `gemini-flash-latest` |
| `base_url` | `WAT_BASE_URL` | the provider's public API |
| `translation_model` | `WAT_TRANSLATION_MODEL` | `gpt-4o-mini` / `openai/gpt-4o-mini` (Gemini: same call) |
| `keep_languages` | `WAT_KEEP_LANGUAGES` (comma separated) | none |
| `translate_to` | `WAT_TRANSLATE_TO` | none (never translate) |
| `timeout_seconds` | `WAT_TIMEOUT` | 120 |

With `translate_to` set, a voice note in any language that is not in
`keep_languages` is posted as `🎤 [de→it] <translation>` followed by
`🗣 <original>`.

The web UI's Transcription page also shows:

- **Chats with their own setting** (per-chat auto-transcription and delivery
  overrides) and a **Recent chats** table (up to 10 recently seen chats
  currently following the default, ready to toggle or override delivery).
- **Recent transcriptions** (persisted in `/data/transcripts.json`, up to 100
  entries, with a **Clear** button) — always recorded regardless of whether
  delivery is `chat`, `self`, or `local`.

## Commands

Only messages **you** send are commands. Replies are English by default;
pick English or Italiano on the System page (top-level `language` in
`config.json`, `en` or `it`).

| Command | Where | Description |
|---|---|---|
| `!t`, `!transcribe`, `!transcription` | any chat | Reply to a voice note to transcribe it; bare `!t` shows current state; `!t on\|off` toggles this chat; `!t global on\|off` sets the global default |
| `!tchats` / `!tchats <n> [on\|off\|default\|reset]` | self-chat only | Lists up to 10 recent chats; send a bare `1`–`10` within 5 minutes to toggle that chat, or pass an explicit action |
| `!status` | self-chat only | Device status, interfaces, addresses, uptime and coordination counters |
| `!password [new]` | self-chat only | Set the web UI password (minimum **4 characters**, no spaces; generates a random one if omitted) |
| `!reset` / `!reset confirm` | self-chat only | Unlink WhatsApp, erase settings and saved WiFi networks, and restart in setup mode |
| `!help` | self-chat only | Show command help |

Command rules:

- **Self-chat restriction**: every non-transcription command only works in
  "Message yourself" (or a single-member group with only you); outside the
  self-chat they are silently ignored.
- **Unambiguous prefix matching**: any unambiguous prefix of an available
  command works (e.g. `!s` for `!status`, `!tr` for `!transcription`). An
  exact match on a command name or alias always wins (so `!t` never collides
  with `!tchats`); an ambiguous prefix replies with the matching candidates.
- **Unknown `!command`**: replies with `!help` in the self-chat, and stays
  silent in other chats.
