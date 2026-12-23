# Images (Buildroot)

Flashable SD-card images for the **Raspberry Pi 1/Zero**, the **Raspberry
Pi 2/3**, the **BeagleBone Black**, and the **Cubieboard 1** (Allwinner A10),
built with Buildroot from a `BR2_EXTERNAL` tree in this directory.

Milestone M6 in [../docs/PLAN.md](../docs/PLAN.md); the hardware validation
checklist is [../docs/hardware.md](../docs/hardware.md); see
[../docs/KERNEL.md](../docs/KERNEL.md) for a detailed guide to how the Go PID 1
binary and the Linux kernel fit together.

## What is in the image

| Partition | Filesystem | Content |
|---|---|---|
| 1 (boot) | FAT | firmware, kernel, device tree, `cmdline.txt`/`extlinux`, **`wat.txt`** |
| 2 (root A) | ext4, **read-only** | barebones appliance rootfs (`wat-root-a`), `wa-transcriber` in `/usr/bin` |
| 3 (root B) | ext4, **read-only** | inactive A/B root slot (`wat-root-b`, empty on fresh image) |
| 4 (DATA) | ext4, label `DATA` | `/data`: session, `config.json`, `wifi.json` — **created at first boot** |

Nothing is written to the root partition; `/tmp`, `/run`, `/var/log`, `/var/lib`
and `/var/lib/misc` are tmpfs (and `/etc/resolv.conf` points to `/tmp/resolv.conf`).
That is what makes the device survive power cuts.

The rootfs is a **barebones appliance** with **no BusyBox, no `/bin/sh`, no
`/etc/inittab`, no `/etc/init.d/*`, no `getty`, no `kmod`/`mdev`, no `util-linux`,
no `dnsmasq`, no `iw`, and no `wpa_cli`**. The only userspace components shipped
alongside `/usr/bin/wa-transcriber` (PID 1) are:

- `e2fsprogs` (`mkfs.ext4`, `e2fsck`) for formatting and checking `/data`
- `wpa_supplicant` (built with `BR2_PACKAGE_WPA_SUPPLICANT_CTRL_IFACE=y`, enforced by `os/check.sh`, so the pure-Go `wpactrl` client talks to it over its Unix control socket) and `hostapd` (driven directly via nl80211)
- WiFi firmware (`mt7662*.bin`, `rtlwifi/rtl8192eu_nic.bin`), `wireless-regdb`, and CA certificates

All supported WiFi and hardware watchdog drivers (`rt2800usb`, `mt76x2u`,
`rtl8xxxu`, `bcm2835_wdt`, `omap_wdt`, `sunxi_wdt`) are compiled directly into
the kernel (`=y`) with `CONFIG_FW_LOADER=y`, so the kernel needs no `modprobe`
or `mdev`. Because built-in drivers probe before `/` is mounted (so
`request_firmware` cannot yet read `/lib/firmware`), PID 1 triggers a
post-rootfs `NL80211_CMD_RELOAD_REGDB` reload and writes unbound USB
interfaces to `/sys/bus/usb/drivers_probe` so `rtl8xxxu` and `mt76x2u` load
their firmware once `/` is mounted.

Software-controlled board LEDs under `/sys/class/leds/*` are turned **off** at
boot by default (set `leds=on` in `wat.txt` to leave them enabled). On boards
with HDMI attached, `wa-transcriber` prints a web UI URL banner on `/dev/tty1`
whenever networking or IP addresses change and reprints the current URLs
alongside every pairing QR refresh.

The watchdog is fed by the binary itself (5 s interval). `kill -STOP` the
process and the board reboots within ~20 s: that is the recovery path.

## Init mode

All four board images boot the transcriber directly as PID 1
(`init=/usr/bin/wa-transcriber` in `extlinux/extlinux.conf` on the BeagleBone
Black and Cubieboard 1, and in `cmdline.txt` on the Raspberry Pi 1 and 2).
`internal/boot` handles every boot task in pure Go — pseudo-filesystems and
tmpfs mounts, hostname, loopback bring-up, `/boot` mount, `configureLEDs`,
`reloadRegDB`, `coldplugUSB` (USB `/sys/bus/usb/drivers_probe` re-probe),
`/data` MBR creation (`internal/part`) and ext4 mount/repair,
`/boot/wat-migrate` eMMC migration, the built-in diagnostic console, and the
HDMI `URLMonitor` — while `internal/sntp` handles clock sync and
`internal/proc` reaps orphaned children. Architecture:
[../docs/ARCHITECTURE.md](../docs/ARCHITECTURE.md) D19 and section 12. The
board defaults live in `cmd/wa-transcriber/initmode.go`, and the kernel command
line overrides any flag as `wat.<flag>=<value>`:

```txt
append root=/dev/mmcblk0p2 ro rootwait ... init=/usr/bin/wa-transcriber wat.network=none
```

## Diagnostic console

There is no login shell, no BusyBox, and no `/bin/sh` on the image. An opt-in
**built-in read-only diagnostic line console** (implemented in pure Go inside
`internal/boot`) can be enabled through `wat.txt`:

| `console=` | Console on |
|---|---|
| `all` (what these images ship) | serial + USB + HDMI |
| `off` | nothing |
| `serial` | the UART header: `/dev/ttyS0` on the BeagleBone (J1, 115200 8N1, 3.3 V USB-TTL adapter) and Cubieboard 1 (UART0), `/dev/ttyAMA0` on the Raspberry Pi 1/2 |
| `usb` | the USB client port as a CDC-ACM gadget, `/dev/ttyGS0`; on a Linux host it appears as `/dev/ttyACM0` |
| `hdmi` | `tty1`, i.e. the HDMI output driven by a USB keyboard on the host port |
| `both` | `serial` + `usb` |
| `all` | `serial` + `usb` + `hdmi` |

When enabled, `wa-transcriber` opens the requested tty directly (and creates
the USB CDC-ACM gadget via configfs for `usb`) and presents a `wat> ` prompt
with read-only inspection commands (`help`, `uptime`, `mem`, `mounts`, `ip`,
`ps`) plus `reboot`. There is no shell and no arbitrary command execution. Set
`console=off` to disable the console completely. The USB path needs the port in
peripheral mode (`ls /sys/class/udc`): both the BeagleBone Black and the
Cubieboard 1 have `CONFIG_USB_CONFIGFS_ACM=y` built in via
`board/common/linux.fragment`; if no UDC or `/dev/ttyGS0` is present yet (such
as on Raspberry Pi 1/2 without a device controller, or while a peripheral
controller finishes probing), the USB console waits in the background without
blocking boot (`USB console waiting for device controller and /dev/ttyGS0`).

Kernel messages never need `console=`: the BeagleBone boots with
`earlycon=uart8250,mmio32,0x44e09000,115200n8 console=ttyS0,115200
console=tty1`, the Cubieboard 1 boots with
`earlycon=uart,mmio32,0x01c28000 console=ttyS0,115200 console=tty1`, and both
omit `quiet`, so the boot log appears on the serial header **and** on an HDMI
monitor from the first line. The Raspberry Pi 1 also sets `uart_2ndstage=1` in
`board/rpi1/config.txt` so the GPU firmware's own boot log appears on
GPIO14/15 at 115200 baud. HDMI output is the cheapest way to see whether a
card booted at all: a BeagleBone that shows nothing on HDMI after power-up is
not running this image (a blank screen with a bare blinking cursor is usually
the on-board eMMC system: hold **S2** while powering to force the microSD).

## Building

Requirements: ~15 GB of disk, network access for the Buildroot download and
the Buildroot source cache, and the usual host tools (`make`, `gcc`, `bison`,
`flex`, `rsync`, `cpio`, `unzip`, `bc`, `perl`).

```bash
make -C os check     # structural checks, no network, seconds
make -C os rpi1      # -> os/_output/rpi1/images/sdcard.img   (Pi 1/Zero, ARMv6)
make -C os rpi2      # -> os/_output/rpi2/images/sdcard.img   (Pi 2/3/Zero 2, ARMv7)
make -C os bbb       # -> os/_output/bbb/images/sdcard.img    (BeagleBone Black, ARMv7)
make -C os cubie     # -> os/_output/cubie/images/sdcard.img  (Cubieboard 1, Allwinner A10, ARMv7)
```

The first build compiles a toolchain, the kernel and U-Boot and takes about
an hour on 12 cores; later builds reuse the download cache in
`os/_buildroot/` and the per-board `os/_output/<board>/` trees.

Measured with Buildroot 2024.02.9 on 12 cores (two 160 MB A/B root slots + boot partition):

| Board | `sdcard.img` | `p1` boot | boot partition contents |
|---|---|---|---|
| Raspberry Pi 1/Zero | ~411 MB (392 MiB) | 64 MB FAT32 (aligned at 8 MiB) | `bootcode.bin`, `start.elf`, `fixup.dat`, `start_cd.elf`, `fixup_cd.dat`, `zImage`, all 13 `bcm2708-rpi-*` + `bcm2835-rpi-*` dtbs, `cmdline.txt`, `config.txt`, `wat.txt` |
| Raspberry Pi 2/3 | ~370 MB (353 MiB) | 32 MB FAT (aligned at 1 MiB) | `bootcode.bin`, `start.elf`, `fixup.dat`, `start_cd.elf`, `fixup_cd.dat`, `zImage`, `bcm2709-*`/`bcm2710-*`/`bcm2836-*`/`bcm2837-*` dtbs, `cmdline.txt`, `config.txt`, `wat.txt` |
| BeagleBone Black | ~369 MB (352 MiB) | 32 MB FAT | `MLO`, `u-boot.img`, `zImage`, `am335x-boneblack.dtb`, `extlinux/`, `wat.txt` |
| Cubieboard 1 (A10) | ~370 MB (353 MiB) | 32 MB FAT (offset 1 MiB) | raw `u-boot-sunxi-with-spl.bin` at 8 KiB; FAT p1: `zImage`, `sun4i-a10-cubieboard.dtb`, `extlinux/`, `wat.txt` |

The image is ~353–411 MB regardless of the card size: it holds `p1` boot (32 MB
on `rpi2`/`bbb`/`cubie`, 64 MB aligned at 8 MiB on `rpi1`) plus two 160 MB A/B
root slots (`p2` `wat-root-a` and `p3` `wat-root-b`); the **end** of the card
stays free for `p4` (`DATA`), created at first boot.

What the Makefile does, in order:

1. `check` — validates this tree (`check.sh`).
2. `buildroot` — downloads and extracts Buildroot **2024.02.9** (LTS), pinned.
3. `prebuilt` — runs both `make -C .. build-arm7` and `make -C .. build-arm6`
   and copies the static binaries to `os/prebuilt/wa-transcriber-linux-armv7`
   and `os/prebuilt/wa-transcriber-linux-armv6`. Go is never run by Buildroot.
4. Buildroot configures the board (`wat_<board>_defconfig`), runs
   `wa-transcriber-dirclean` (plus `rpi-firmware-dirclean` on `rpi1`/`rpi2`),
   and builds with `BR2_EXTERNAL=os`.
5. `mkimage.sh` labels `rootfs.ext4`, creates the empty 160 MB `rootfs-b.ext4`,
   and runs Buildroot's `genimage` with `board/<board>/genimage.cfg` to produce
   `sdcard.img`.

Note on incremental rebuilds: Buildroot only re-runs a package's configure/build
steps when its build directory is cleaned. If you change a package sub-option
in a defconfig (for example `BR2_PACKAGE_WPA_SUPPLICANT_CTRL_IFACE`) on an
existing `os/_output/<board>` tree, clean that package first (e.g.
`make -C os/_output/rpi1 wpa_supplicant-dirclean`) or run `make -C os clean`.

`make -C os distclean` removes everything it downloaded or built.

To build all board images, stage their 160 MiB `rootfs.ext4` OTA slot images,
sign `manifest.json` and publish a GitHub release in one step, run
`make release-images KEY=$HOME/wat-update.key` from the repository root. See
[../docs/image-release.md](../docs/image-release.md) for the full procedure.

## Writing the card and first boot

```bash
# Linux/macOS (find the card first: lsblk / diskutil list)
sudo dd if=os/_output/rpi2/images/sdcard.img of=/dev/sdX bs=4M conv=fsync status=progress
```

On Windows use Raspberry Pi Imager ("Use custom image") or balenaEtcher.

Before ejecting, open the small FAT partition and edit **`wat.txt`**: set
`setup_ap_key` to your own WPA2 passphrase (8–63 characters), `country` to
your country code, optionally `hostname=` (mDNS `<hostname>.local`, default
`wa`), `leds=on` if you want on-board LEDs left enabled (they are turned off by
default), and `console=` to enable or disable the read-only diagnostic console
(see [Diagnostic console](#diagnostic-console)). The partition is mounted
read-only at `/boot` at boot, and the file is only read then.

`wat.txt` can also carry the WiFi network itself, which skips the setup AP
entirely on the first boot:

```ini
wifi_ssid=Casa
wifi_passphrase=change-me-too
```

The device imports both lines into `/data/wifi.json` when the network manager
starts (the passphrase becomes the WPA key and is never stored, and the
network appears on the Network page like one added there). Importing is
idempotent: an unchanged `wat.txt` does not reorder the saved networks, so a
network added later in the UI is not pushed behind it. An explicit empty
`wifi_passphrase=` is accepted for an open network (`key_mgmt=NONE`); a missing
`wifi_passphrase` line or a non-empty passphrase outside 8–63 characters is
logged as a warning and ignored, and the device falls back to the setup AP.
**The boot partition is unencrypted**: anyone who takes the card reads the
passphrase, and it stays there after the import — `console=` ships as `all`
for the same reason (physical access), so treat a card with `wifi_passphrase`
in it as a secret.

First boot:

1. Power the board with no cable and no saved network. After ~30 s a WiFi
   network **`WA-Setup-XXXX`** appears (XXXX = last four hex digits of the
   MAC address).
2. Join it with the key from `wat.txt`. The captive portal opens the web UI
   by itself; if not, open `http://192.168.4.1/` or `http://wa.local/`.
3. Set the web UI password, link WhatsApp, then add your home WiFi on the
   Network page. The AP disappears and the device joins your network;
   `http://wa.local/` works from any computer on it.

With `wifi_ssid`/`wifi_passphrase` in `wat.txt` steps 1 and 2 do not happen:
the device joins the named network while it boots (Ethernet, if plugged, is
tried at the same time) and the UI is reachable at `http://wa.local/` from
that network.

`/data` (**partition 4**) is created on that first boot and is where everything
persistent lives: back it up by copying the partition (or at least
`session.db*` and `config.json`). Reflashing the image with `dd` rewrites the
whole card and erases partition 4 — restore the two files from your backup
instead (or use the web UI backup/restore on the System page); without
`session.db` you must pair again.

## Changing the configuration

- Board configuration: `configs/wat_<board>_defconfig`. Two deliberate
  differences from Buildroot's own defconfigs: U-Boot is fetched from GitHub
  (`BR2_TARGET_UBOOT_CUSTOM_TARBALL`) because `ftp.denx.de` hangs on IPv6
  from some networks, and the toolchain is musl.
  (`make -C os menuconfig-<board>` to explore, then `savedefconfig`).
  Remember that changing a package sub-option in an existing
  `os/_output/<board>` tree requires `<pkg>-dirclean` (or `make -C os clean`)
  so Buildroot actually rebuilds that package.
- Kernel drivers and consoles: `board/common/linux.fragment` compiles all WiFi
  and watchdog drivers built-in (`=y`) with `CONFIG_FW_LOADER=y`, and enables
  `CONFIG_FB`, `CONFIG_FB_SIMPLE`, `CONFIG_DRM_FBDEV_EMULATION`,
  `CONFIG_FRAMEBUFFER_CONSOLE` (HDMI `/dev/tty1`), and
  `CONFIG_USB_CONFIGFS_ACM` (USB CDC-ACM diagnostic console on BBB and
  Cubieboard 1).
- WiFi firmware: `BR2_PACKAGE_LINUX_FIRMWARE` in the defconfigs, trimmed to
  the two drivers the fragment enables (`MEDIATEK_MT76X2E` for
  `mt7662*.bin`, `RTL_81XX` for `rtlwifi/rtl8192eu_nic.bin`). A driver
  without its blob probes and fails (`Fatal - failed to load firmware`, no
  `wlan0`), so `make -C os check` refuses a defconfig that enables one of
  those drivers without the matching firmware package. `post-build.sh`
  links `mediatek/mt7662*.bin` at the top of `/lib/firmware`, where the
  6.1 kernel asks for it.
- Partition layout: `board/<board>/genimage.cfg`.
- Root filesystem post-processing: `board/common/post-build.sh` and
  `board/<board>/post-build.sh`.
- Internal storage: installing from SD onto internal flash (`-flash` / System
  card) applies to the **BeagleBone Black eMMC** only — the Cubieboard 1 has
  raw NAND (SD-only) and the Raspberry Pi 1/2 have no internal flash.

After changing a defconfig by hand, run `make -C os check` and then rebuild.
