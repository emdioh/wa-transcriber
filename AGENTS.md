# Notes for coding agents

Project rules, architecture and milestones are in
[docs/PLAN.md](docs/PLAN.md) (working rules + milestones),
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) (decisions D1–D19; do not change
without discussing) and [docs/STATUS.md](docs/STATUS.md) (what is verified).
Read them before larger changes.

## Current state (2026-12-23)

All code work that needs no hardware or live phone is merged into `main`
(including M12 / D19 barebones PID 1 appliance; the historical `kernelwa`
branch has been merged and retired).

- **Four supported boards on `main`**: Raspberry Pi 1/Zero (`rpi1`, ARMv6),
  Raspberry Pi 2/3 (`rpi2`, ARMv7), BeagleBone Black (`bbb`, ARMv7), and
  Cubieboard 1 (`cubie`, Allwinner A10 ARMv7, `wat-byw`). All four build as
  barebones PID 1 A/B Buildroot images (`BR2_INIT_NONE=y`, no BusyBox/shell,
  pure-Go `internal/boot`, `internal/part`, `internal/proc`, `internal/sntp`,
  and pure-Go `netmgr` `apsrv`/`dhcpc`/`netops`/`wpactrl.go`; enforced by
  `make -C os check`).
- **Hardware-verified milestones**:
  - **Pi 1 (ARMv6)** boots PID 1 end to end on real hardware: `/data` creation
    & mount, Ethernet DHCP, SNTP clock sync, WhatsApp pairing QR on the web
    UI, and `wlan0` bring-up after `wat-jrv`.
  - **Cubieboard 1** boots on real hardware (onboard flash is raw NAND, so it
    runs SD-only; `internal/flash` is BBB eMMC only).
  - **BeagleBone Black**: SD-to-eMMC install & migration (M11) and M9 binary
    update flow (check, install, promote, 3-crash rollback, mid-download
    `kill -9`) verified on hardware; `rpi2` boots under `qemu -M raspi2b`.
  - **M2** coordination experiment done (2026-12-22,
    [docs/experiments/M2-results.md](docs/experiments/M2-results.md): V1/V3
    20/20, p95 950 ms, zero notifications); claim mode is now ON by default
    (`-coord-claims=true`).
  - **M7** Docker image (24.5 MB) verified end to end on amd64 with Podman;
    `make dist` builds all 4 binaries (`armv6`, `armv7`, `arm64`, `amd64`).
- **Recent features shipped & tested**:
  - Bot & transcription: unified `!t`/`!transcribe`/`!transcription` + prefix
    matching (`wat-op7`), self-chat scoping & `!help` on unknown `!command`
    (`wat-3eo`), `chats.json` overridden + 10 recent chats (`wat-34s`),
    `!tchats` 5-minute snapshot & bare `1..10` toggles (`wat-8n1`), delivery
    modes `chat`/`self`/`local` + `transcripts.json` Recent transcriptions card
    (`wat-wnp`), unified `MinPasswordLen = 4`.
  - Networking, boot & releases: mDNS RFC 6762 §8.1 probing, MAC fallback &
    DNS-SD `_wat._tcp.local.` LAN peer discovery list on `/` & `/network`
    (`wat-0sa`), HDMI URL banner & QR reprinting (`wat-n1e`), `reloadRegDB` +
    `reprobeUnboundUSB` (`wat-jrv`), on-demand temporary `wpa_supplicant` for
    `Scan` (`wat-kz8`), 2 KiB stderr tail in `execRunner.Start` (`wat-avv`),
    `leds=` control (`wat-dlu`), open WiFi networks (`wat-qro`), persisted
    `ap_policy` (`wat-xwn`), nl80211 AP capability reporting (`wat-vrg`), M9
    slow-link hardening (`wat-t3l.8`), M10 factory-slot reporting (`wat-kfd.7`),
    and local release targets `make release` & `make release-images`.

**Remaining open work** (hardware / owner-only items; see `bd ready` for live
status):

1. **M12 BBB PID 1 boot** (`wat-b14.1`): verify the barebones PID 1 image on
   the BeagleBone Black.
2. **M5b network validation**: WiFi dongle AP-mode gate and on-device WiFi /
   setup-AP / captive-portal / soak scenarios across boards, plus `wat.txt`
   WiFi provisioning check (`wat-8cw`) and phone `.local` test (`wat-f2z.14`).
3. **M6 runtime exit criteria**: boot-time/RAM budgets, 50 power cuts, and
   watchdog test on the boards → v1.0.
4. **M9/M10 field tests & image release**: Pi 2 & power-cut binary update test
   (`wat-t3l.6`), publish a full 4-board image release and test live OTA image
   update + power cuts (`wat-hf9`; U-Boot bootcounter `wat-kfd.6` was dropped),
   and publish `rpi1.img` once validated (`wat-gjc`).
5. **M3b live 2-account test** (`wat-czz.4`): verify 0 duplicates / 0 missing
   voice notes with two real accounts and claim mode on by default.
6. **M7/M8 leftovers**: run the container image on an arm64/armv7 host
   (optionally make the ghcr package public), and read Italian bot replies in
   a real chat.

## Environment

- Go 1.26 (from `go.mod`); run `gofmt`, `go vet ./...`, `go test -race ./...`
  before every commit.
- `make build`, `make dist`, `make test`, `make release`,
  `make release-images`, `make -C os check` are the usual commands. Buildroot
  output lives in `os/_output/` (ignored, large).
- **GitHub is available**: the `gh` CLI is authenticated as `emdioh` with
  `repo` and `workflow` scopes, and the git remote is
  `https://github.com/emdioh/wa-transcriber`. Push branches, create/edit
  pull requests, watch or re-run CI (`gh run view --log-failed`), tag
  releases and inspect release assets directly. `main` is the default and
  working branch; `claude/brave-gates-yijj1l` is the historical feature
  branch that was fast-forwarded into `main` on 2026-11-20. Branch
  protection is not enabled yet.
- **Docker: no daemon** (`/var/run/docker.sock` gives permission denied),
  but **rootless Podman works** for building and running:
  `podman build --format docker -t wa-transcriber:test .` (the default OCI
  format drops `HEALTHCHECK`), `podman run -d --name wat -p 8080:8080
  -v wat-data:/data wa-transcriber:test`, `podman logs wat`, and a `busybox`
  helper to inspect volumes. Short image names need
  `~/.config/containers/registries.conf` with
  `unqualified-search-registries = ["docker.io"]`. The image is `scratch`,
  so use a helper container, not `podman exec`, to look inside.
- Anything needing a real WhatsApp account, a phone, a board, a WiFi dongle
  or real network interfaces must be done by the owner: tests use the
  existing fakes/interfaces.
- Never commit `data/`, `dist/`, the built binary or secrets. Never log
  secrets (API keys, passwords, WiFi passphrases, setup AP key).

## Communication

- Give the owner copy-paste commands for anything that needs GitHub Actions
  minutes, Docker, hardware or a phone, and say exactly what result to send
  back.
- Keep commits imperative and ≤ 72 chars in the subject, with a short body
  saying why. One milestone step per commit/PR when possible.
- Update `docs/STATUS.md` when something is verified or a limitation
  changes; update `docs/ARCHITECTURE.md` when a design detail changes.

## Subagents: one worktree each, merged and removed when done

Every subagent writes code in its **own git worktree**, never in the primary
checkout, and the task ends with the branch merged into `main` and the worktree
gone. The primary checkout stays the place where docs, the beads database and
the final commits live.

Create it before dispatching, and hand the path to the subagent as its working
directory:

```bash
git worktree add -b <topic> ../wa-transcriber-<topic>     # e.g. -b backup-restore
```

Tell the subagent, in the task text: this path is its only checkout, it commits
on its own branch, it does not switch branches, push, touch `docs/`, `os/` or
the beads database. Say what it must not edit, because a worktree is not an
isolation boundary for the *board* or the Dolt database — only for the files.

When it reports back:

1. `git -C ../wa-transcriber-<topic> status --short` — a clean worktree is a
   precondition for `git worktree remove`; anything uncommitted there is lost
   when the worktree goes, so harvest it first (a killed subagent leaves edits
   and sometimes useful ones).
2. `git log --oneline --all --decorate -5` — check the work really landed on
   the topic branch. A subagent that commits from the wrong working directory
   puts it on `main` directly (that happened once with the backup feature);
   the decoration shows it before any cleanup.
3. Run the suite **in the worktree**: `gofmt -l cmd internal tools`,
   `go vet ./...`, `go test -race ./...`. A green branch is the merge
   condition, not a green primary checkout.
4. Merge on `main`: `git merge --no-ff <topic>` (a merge commit keeps the
   subagent's work identifiable), then
   `git worktree remove ../wa-transcriber-<topic>`, `git branch -d <topic>`,
   `git worktree prune`. Finish with `git worktree list` showing only the
   primary checkout — if it lists more, the cleanup is not done.
5. File and close the beads in the **primary** checkout, together with the
   status/doc updates, and commit them there.

## Work tracking: beads (`bd`)

Work items live in the beads database (`.beads/`, Dolt, issue prefix `wat`),
not in markdown TODO lists. `docs/PLAN.md` stays the milestone *design* (gates,
steps, exit criteria); each active milestone is an epic and each actionable
step a child task. History is committed with the repo, so `.beads` changes go
in the same commit as the work they describe.

```bash
bd ready                  # what can be started now (unblocked)
bd show wat-xxxx          # details
bd update wat-xxxx --claim    # take it
bd close wat-xxxx         # done
bd prime                  # full workflow reference
```

Rules:

- File a bead for every follow-up you discover instead of only mentioning it
  in a reply; put the bead id in the commit body and in `docs/STATUS.md` when
  a milestone state changes.
- Close the bead in the same commit that finishes the work, and update
  `docs/STATUS.md`/`docs/ARCHITECTURE.md` as the rules above require — beads
  does not replace those documents.
- Anything needing a phone, a board or a network stack is owned by the owner:
  create the bead, hand over the exact steps, and keep it open until the
  owner reports the result.
