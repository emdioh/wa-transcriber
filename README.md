# wa-transcriber

A small static binary that links to your WhatsApp account as a companion
device and transcribes voice notes. Built for headless boards (Raspberry Pi 2,
BeagleBone Black) and Docker.

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): architecture and the decisions behind it
- [docs/STATUS.md](docs/STATUS.md): what is done and verified, known limitations
- [docs/PLAN.md](docs/PLAN.md): remaining milestones, step by step, with exit criteria

Status: milestones 1, 3, 4, 5 (code), 6 (build side), 7 (CI, releases,
multi-arch image and the full amd64 container flow; an arm host is still
untested) and 8 (code) — see [STATUS.md](docs/STATUS.md).

## Build

Requires Go 1.26 (downloaded automatically by the `go` command if older).

```bash
make build        # ./wa-transcriber for this machine
make dist         # dist/: linux armv7 (Pi 2, BeagleBone Black), arm64, amd64
make test
```

## Run

```bash
./wa-transcriber -data ./data
```

Open the web UI (`http://<device>/`, or `-listen :8080` on a dev machine),
choose a password and link WhatsApp from the WhatsApp page. A QR code is also
printed in the terminal: WhatsApp → Settings → Linked devices →
Link a device. To pair with a code instead (no camera needed):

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
``` `docker inspect` shows the health status: the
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
| `-healthcheck` | — | probe the local UI and exit 0/1 (used by the image's `HEALTHCHECK`) |
| `-network` | `WAT_NETWORK` | `none` (`managed` on the image) |

## Flashing an SD card

Images for the Raspberry Pi 1, Raspberry Pi 2, BeagleBone Black and
Cubieboard 1 are built with Buildroot ([os/README.md](os/README.md)):

```bash
make -C os check          # validates the build tree, a few seconds
make -C os rpi1           # os/_output/rpi1/images/sdcard.img
make -C os rpi2           # os/_output/rpi2/images/sdcard.img
make -C os bbb            # os/_output/bbb/images/sdcard.img
make -C os cubie          # os/_output/cubie/images/sdcard.img
sudo dd if=os/_output/rpi2/images/sdcard.img of=/dev/sdX bs=4M conv=fsync status=progress
```

Before ejecting, edit `wat.txt` on the small FAT partition (`setup_ap_key`,
`country`, and `console=`: the images ship `console=all`, a login shell on
HDMI, the USB port and the UART header, with **root and no password** — set
`console=off` for a device anyone else can reach. See
[os/README.md](os/README.md#debug-console)). The partition is mounted
read-only at `/boot` and the file is read at boot. First boot: the board
publishes `WA-Setup-XXXX`, a phone joins
it and the captive portal opens the web UI; then link WhatsApp and add your
home WiFi. The root filesystem is read-only and `/data` is created on first
boot, so power cuts are safe. Reflashing erases `/data`: back up
`session.db*` and `config.json` first (without the session you must pair
again).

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
  board's image (`rpi1`, `rpi2`, `beagle`, `cubie`), writes it to the
  *inactive* root slot, reads it back to verify SHA-256, switches the boot
  file and reboots. `/data` (settings, WhatsApp session, saved WiFi
  networks) is untouched, so the device stays paired and rolling back to the
  other slot loses no messages. When an automatic check sees both, it prefers
  the board image (one download, one reboot).
- **Retention and rollback**: `/data/bin` only ever keeps current + previous
  (+ a staged next download) and prunes older files automatically; OS updates
  keep the two A/B root slots. A new binary or switched root slot must stay
  up for 60 s to confirm; after **3 unconfirmed starts** the device
  automatically rolls back to the previous binary or slot.

Every release manifest must be signed with the offline Ed25519 key or devices
refuse it (CI publishes only the unsigned `manifest.json`; the public key
compiled into the binary lives in
[release/update-pubkey.txt](release/update-pubkey.txt)):

```bash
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
- **WiFi**: networks saved from the Network page; the passphrase is turned
  into the WPA PSK immediately and never stored.
- **Setup access point**: `WA-Setup-XXXX` (WPA2) with a captive portal, so a
  phone that joins it lands on the web UI. The key comes from
  `setup_ap_key=` in `wat.txt` on the boot partition; without the file a
  fallback key `wa-setup-<6 hex>` derived from the MAC is used (a warning is
  logged).
- **`wa.local`** resolves on the LAN through mDNS.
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
    "provider": "openai",
    "api_key": "sk-...",
    "keep_languages": ["it", "en"],
    "translate_to": "it"
  }
}
```

| config.json | Env | Default |
|---|---|---|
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

## Commands

Only messages **you** send are commands. Replies are English by default;
pick English or Italiano on the System page (top-level `language` in
`config.json`, `en` or `it`).

| Command | Where |
|---|---|
| `!t` (reply to a voice note) | any chat |
| `!transcription [global] [on\|off]` | any chat |
| `!status`, `!password [new]`, `!reset`, `!help` | only "Message yourself" (or a group with only you) |
