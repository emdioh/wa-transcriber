# How the Go Code and the Linux Kernel Fit Together

`wa-transcriber` runs on embedded boards as a **barebones single-binary appliance**
(architecture decision D19 in [ARCHITECTURE.md](ARCHITECTURE.md)): there is no
BusyBox, no `/bin/sh`, no `systemd`/`inittab`, no `kmod`/`modprobe`, no `mdev`,
no `util-linux`, no `dnsmasq`, no `iw`, and no `wpa_cli`. The kernel boots
straight into `/usr/bin/wa-transcriber` as **PID 1**, and the Go binary talks
directly to Linux through syscalls, ioctls, netlink sockets, raw packets,
`/proc`, `/sys`, `/dev`, and configfs.

This guide maps every boundary between the Go code and the Linux 6.1 kernel on
the four supported boards: **Raspberry Pi 1/Zero** (`rpi1`, ARMv6),
**Raspberry Pi 2/3** (`rpi2`, ARMv7), **BeagleBone Black** (`bbb`, ARMv7), and
**Cubieboard 1** (`cubie`, Allwinner A10 ARMv7).

---

## 1. Big Picture

```mermaid
flowchart TB
    BL["Bootloader\n(RPi start_cd.elf or U-Boot SPL)\npasses init=/usr/bin/wa-transcriber"]
    K["Linux 6.1 Kernel\nBuilt-in (=y) WiFi, Watchdog, FB, USB-ACM\nMounts read-only ext4 rootfs + devtmpfs"]
    GO["PID 1: /usr/bin/wa-transcriber\nStatic Go binary (CGO_ENABLED=0, no libc)"]

    subgraph KERNEL_IF["Direct Kernel Interfaces (from Go)"]
        VFS["VFS / Mounts\nmount(2), umount(2), MS_REMOUNT\n/proc, /sys, /dev, tmpfs, /boot, /data"]
        SYSFS["sysfs / procfs / configfs\n/sys/class/{net,block,leds,udc,tty}\n/sys/bus/usb/drivers_probe\n/sys/kernel/config/usb_gadget\n/proc/{cmdline,meminfo,self/mountinfo,<pid>/stat}"]
        IOCTL["Device ioctls & Syscalls\nBLKGETSIZE64, BLKPG, BLKRRPART\nSIOC{G,S}IFFLAGS, TC{G,S}ETS\nWDIOC_KEEPALIVE, clock_settime, adjtimex\nwait4, execve, sync, reboot, sethostname"]
        NET["Network Sockets\nAF_NETLINK (NETLINK_ROUTE + nl80211)\nAF_PACKET (ETH_P_ARP)\nUDP (:67, :68, :53, :123, 224.0.0.251:5353)"]
        BLK["Raw Block & TTY Devices\n/dev/mmcblkXp{1..4}, /dev/watchdog\n/dev/kmsg, /dev/tty{1,S0,AMA0,GS0}"]
    end

    subgraph C_TOOLS["Only 3 External C Binaries (musl libc)"]
        E2FS["e2fsprogs\nmkfs.ext4, e2fsck"]
        WPA["wpa_supplicant (-D nl80211)\ncontrolled via AF_UNIX datagram"]
        HAPD["hostapd (-D nl80211)\nstations queried via nl80211"]
    end

    BL --> K --> GO
    GO --> VFS
    GO --> SYSFS
    GO --> IOCTL
    GO --> NET
    GO --> BLK
    GO -. "exec + proc.Table" .-> E2FS
    GO -. "exec + /run/wat/wpa/<iface>" .-> WPA
    GO -. "exec + hostapd.conf" .-> HAPD
```

### Static Go vs. musl C Boundary
- `/usr/bin/wa-transcriber` is cross-compiled with `CGO_ENABLED=0` (`Makefile`),
  producing a completely **static ELF binary** that invokes Linux syscalls
  directly via `golang.org/x/sys/unix` and `syscall`, with embedded timezone
  data (`_ "time/tzdata"`). Go itself has **zero libc dependency**.
- Buildroot enables `BR2_TOOLCHAIN_BUILDROOT_MUSL=y` solely for the three C
  programs that remain in the rootfs:
  1. **`e2fsprogs`** (`mkfs.ext4`, `e2fsck`) — formatting and repairing `/data`.
  2. **`wpa_supplicant`** (with `BR2_PACKAGE_WPA_SUPPLICANT_NL80211=y` and
     `BR2_PACKAGE_WPA_SUPPLICANT_CTRL_IFACE=y`) — WPA/WPA2/WPA3 client
     handshake.
  3. **`hostapd`** (with `BR2_PACKAGE_HOSTAPD_DRIVER_NL80211=y`) — WPA2-PSK
     setup access point.

---

## 2. Boot Handoff: Bootloader → Kernel → PID 1

### Kernel Command Lines
Every board's bootloader mounts slot A (`p2`) read-only and hands PID 1
directly to our binary:

| Board | Boot file | Kernel cmdline highlights |
|---|---|---|
| `rpi1`, `rpi2` | `os/board/rpi{1,2}/cmdline.txt` | `root=/dev/mmcblk0p2 rootfstype=ext4 ro rootwait console=tty1 console=ttyAMA0,115200 init=/usr/bin/wa-transcriber` |
| `bbb` | `os/board/bbb/extlinux.conf` | `root=/dev/mmcblk0p2 rootfstype=ext4 ro rootwait earlycon=uart8250,mmio32,0x44e09000,115200n8 console=ttyS0,115200 console=tty1 init=/usr/bin/wa-transcriber` |
| `cubie` | `os/board/cubie/extlinux.conf` | `root=/dev/mmcblk0p2 rootfstype=ext4 ro rootwait earlycon=uart,mmio32,0x01c28000 console=ttyS0,115200 console=tty1 init=/usr/bin/wa-transcriber` |

Notice the `console=` ordering: Linux prints kernel messages (`printk`) to
**every** listed console, but binds `/dev/console` (PID 1's stdin/stdout/stderr)
to the **last** `console=` argument (`ttyAMA0` on Raspberry Pi, `tty1` on BBB
and Cubieboard).

### Telling Appliance PID 1 Apart from Container PID 1
A container's entrypoint also has `os.Getpid() == 1`, so PID 1 alone is not
enough (`internal/boot/boot.go`):

1. `boot.InitRequested()` checks `os.Getpid() == 1`.
2. If `/proc/cmdline` does not exist yet (because nobody mounted `/proc` before
   us), it calls `unix.Mount("proc", "/proc", "proc", 0, "")`.
3. It reads `/proc/cmdline` and checks `CmdlineNamesUs` for
   `init=*wa-transcriber*`.

When `asInit` is true (`cmd/wa-transcriber/main.go`, `initmode.go`):
- `setInitEnv` sets `PATH=/sbin:/usr/sbin:/bin:/usr/bin` (the kernel gives init
  a minimal environment).
- `applyInitDefaults` merges flags in strict precedence order:
  **CLI flags > `WAT_*` env vars > `wat.<flag>=<val>` tokens in `/proc/cmdline` > `initDefaults`**
  (`-data /data`, `-listen :80`, `-network managed`, `-watchdog /dev/watchdog`,
  `-update-dir /data/bin`, `-image-update /data`,
  `-bootstrap /usr/bin/wa-transcriber`).

### PID 1 Must Never Exit (`boot.Crash`)
If PID 1 returns or panics, Linux immediately halts with
`Kernel panic - not syncing: Attempted to kill init!`, wedging a headless board
until someone pulls power. In `cmd/wa-transcriber/main.go`, both `recover()` and
any fatal error from `run()` route to `boot.Crash` (`internal/boot/crash_linux.go`):

1. Opens `/dev/kmsg` (`O_WRONLY`) and writes the fatal error so it appears on
   every active kernel console (serial + HDMI).
2. Calls `unix.Sync()` and `unix.Reboot(unix.LINUX_REBOOT_CMD_RESTART)`.
3. If `reboot(2)` somehow fails, loops `time.Sleep(time.Hour)` — deliberately
   **not** `select {}`, which would trip Go's all-goroutines-asleep deadlock
   detector and exit PID 1 — so the armed hardware watchdog resets the board.

---

## 3. Kernel Config vs. Userspace Contract

Because the rootfs has no `kmod`, no `mdev`, and no initramfs, all hardware
drivers needed by the appliance are compiled **directly into the kernel (`=y`)**
in [os/board/common/linux.fragment](../os/board/common/linux.fragment):

- **Firmware loader & WiFi stack:** `CONFIG_FW_LOADER=y`, `CONFIG_WIRELESS=y`,
  `CONFIG_WLAN=y`, `CONFIG_CFG80211=y`, `CONFIG_MAC80211=y`, `CONFIG_RFKILL=y`
- **USB WiFi drivers:** `CONFIG_RT2800USB=y` (Ralink RT5370),
  `CONFIG_MT76x2U=y` (MediaTek MT7612U), `CONFIG_RTL8XXXU=y` (Realtek
  RTL8188/8192, client-only)
- **Watchdogs:** `CONFIG_BCM2835_WDT=y` (RPi 1/2), `CONFIG_OMAP_WDT=y` (BBB),
  `CONFIG_SUNXI_WATCHDOG=y` (Cubieboard 1)
- **HDMI console & USB CDC-ACM gadget:** `CONFIG_FB=y`, `CONFIG_FB_SIMPLE=y`,
  `CONFIG_DRM_FBDEV_EMULATION=y`, `CONFIG_FRAMEBUFFER_CONSOLE=y`,
  `CONFIG_CONFIGFS_FS=y`, `CONFIG_USB_CONFIGFS=y`, `CONFIG_USB_CONFIGFS_ACM=y`

`os/board/common/post-build.sh` pre-creates all mountpoints on the read-only
rootfs, symlinks `/etc/resolv.conf -> /tmp/resolv.conf` (so Go's DHCP client can
update DNS on tmpfs), and symlinks `/lib/firmware/mt7662{,_rom_patch}.bin` from
`mediatek/` where Linux 6.1's `mt76x2u` expects them.

### Solving the Built-In (`=y`) Firmware Race
With built-in WiFi drivers and no initramfs, the kernel enumerates USB dongles
and initializes `cfg80211` **before** mounting the ext4 root filesystem:

```
t = 6.24s  rtl8xxxu / mt76x2u probe() -> request_firmware() -> -ENOENT (-2) -> probe fails (-11)
t = 6.29s  cfg80211 init              -> request_firmware("regulatory.db") -> -ENOENT (-2)
t = 6.38s  VFS: Mounted root (ext4) readonly   <-- /lib/firmware is available now
t = 6.42s  Run /usr/bin/wa-transcriber as PID 1
```

Once PID 1 runs (`/` and `/lib/firmware` are mounted), `internal/boot/modules.go`
recovers both cleanly without needing `kmod` or an initramfs:
1. **`reloadRegDB()`** calls `netops.ReloadRegDB()`, sending
   `NL80211_CMD_RELOAD_REGDB` (cmd `126`) over `NETLINK_GENERIC` so `cfg80211`
   re-reads `/lib/firmware/regulatory.db`.
2. **`reprobeUnboundUSB()`** globs `/sys/bus/usb/devices/*/modalias`, finds any
   USB interface (`*:*`, e.g. `1-1.2:1.0`) without a `driver` symlink, and
   writes its interface name to `/sys/bus/usb/drivers_probe`. The kernel
   re-runs `probe()`, `request_firmware()` succeeds against `/lib/firmware/`,
   and `wlan0` appears. Already-bound interfaces have a `driver` symlink and are
   skipped, keeping re-execs idempotent.

---

## 4. PID 1 Initialization Sequence (`internal/boot`)

`boot.Setup` (`internal/boot/boot.go`) runs once on cold boot and again after
every `syscall.Exec` restart/update, so **every step is idempotent**.

```mermaid
sequenceDiagram
    participant K as Linux Kernel
    participant B as boot.Setup (PID 1)
    participant M as main.go Runtime

    K->>B: exec /usr/bin/wa-transcriber (ro /, devtmpfs)
    B->>K: unix.Mount /proc, /sys, /dev, /dev/pts, tmpfs (/dev/shm, /tmp, /run, /var/*)
    B->>K: SIOCSIFFLAGS IFF_UP on lo
    B->>K: Resolve root disk (/proc/self/mountinfo + /sys/dev/block) & mount p1 -> /boot (vfat, ro)
    B->>K: Read /boot/wat.txt -> unix.Sethostname & quiet /sys/class/leds/*
    B->>K: NL80211_CMD_RELOAD_REGDB + write unbound USB ifaces to /sys/bus/usb/drivers_probe
    B->>K: Start diagnostic console (ttyS0/ttyAMA0, tty1, configfs USB gadget -> ttyGS0)
    B->>K: Find/create p4 (MBR + BLKPG_ADD_PARTITION + mkfs.ext4) & mount -> /data (e2fsck -p on failure)
    B->>K: Apply /boot/wat-migrate if present (atomic copy + remount /boot rw/ro)
    B->>M: Boot ready -> start proc.ReapLoop, netmgr, HDMI URLMonitor, web UI, watchdog, SNTP, WhatsApp
```

### Step-by-Step Details
1. **Pseudo-filesystems & tmpfs (`mounts.go`, `os_linux.go`):**
   Checks `/proc/self/mountinfo` (field 5, unescaping octal escapes like `\040`
   and resolving symlinks via `filepath.EvalSymlinks` so `/var/log -> ../tmp`
   isn't mounted twice) before calling `unix.Mount` (tolerating `EBUSY`):
   - `proc` → `/proc`, `sysfs` → `/sys`, `devtmpfs` → `/dev`,
     `devpts` → `/dev/pts` (`gid=5,mode=620`)
   - `tmpfs` (`MS_NOSUID|MS_NODEV`) → `/dev/shm` (16M), `/tmp` (64M),
     `/run` (32M), `/var/log`, `/var/lib`, `/var/lib/misc` (8M each)
2. **Loopback up (`os_linux.go`):**
   Opens an `AF_INET`/`SOCK_DGRAM` socket and sets `IFF_UP` on `lo` via
   `SIOCGIFFLAGS` / `SIOCSIFFLAGS` so local health checks (`127.0.0.1`) work.
3. **Boot partition (`disk.go`):**
   Reads the root mount's `major:minor` from `/proc/self/mountinfo` field 3,
   resolves `/sys/dev/block/<maj>:<min>` to `/dev/<part>`, derives whole disk +
   partition 1 (`p1`), waits up to 10 s for the block node, and mounts `vfat`
   at `/boot` with `MS_RDONLY|MS_NOSUID|MS_NODEV|MS_NOEXEC`.
4. **Hostname & board LEDs (`boot.go`, `leds.go`):**
   - Reads `hostname=` from `/boot/wat.txt` (falling back to `/etc/hostname`)
     and calls `unix.Sethostname`.
   - Unless `leds=on` is set in `wat.txt`, iterates `/sys/class/leds/*` and
     writes `"none"` to `trigger` **before** writing `"0"` to `brightness`
     (silencing Cubieboard's green heartbeat LED, BBB's user LEDs, and Pi's ACT
     LED).
5. **Wireless recovery (`modules.go`):**
   Calls `reloadRegDB()` then `coldplugUSB()` (`loadUSBModaliases` for legacy
   modular kernels + `reprobeUnboundUSB` via `/sys/bus/usb/drivers_probe`).
6. **Diagnostic console & HDMI (`console.go`, `hdmi.go`, `os_linux.go`):**
   - Controlled by `console=` (`off|serial|usb|hdmi|both|all`) in `wat.txt`.
     Serves a pure-Go read-only diagnostic prompt (`wat> `) with `help`,
     `uptime` (`/proc/uptime`), `mem` (`/proc/meminfo`), `mounts`
     (`/proc/self/mountinfo`), `ip`, `ps` (`/proc/<pid>/{comm,cmdline}`), and
     `reboot` (`unix.Sync` + `unix.Reboot`).
   - Serial TTYs are selected from `/proc/device-tree/model` (`ttyS0` on
     BBB/Cubieboard, `ttyAMA0` on Raspberry Pi) and configured to 115200 8N1
     canonical mode via `TCGETS`/`TCSETS` (`O_RDWR|O_NOCTTY`).
   - USB CDC-ACM gadget mounts `configfs` at `/sys/kernel/config`, populates
     `/sys/kernel/config/usb_gadget/wat` (`idVendor=0x1d6b`, `idProduct=0x0104`,
     `functions/acm.usb0`), binds the first entry in `/sys/class/udc` to `UDC`,
     and serves the console on `/dev/ttyGS0`.
   - HDMI URL banners and pairing QR refreshes write to `/dev/tty1`
     (`O_WRONLY|O_APPEND|O_NOCTTY`). `boot.ConsoleIsTTY("tty1")` reads the
     **last** token of `/sys/class/tty/console/active` so `main.go` writes QR
     codes to `/dev/tty1` on Raspberry Pi (where `/dev/console` is `ttyAMA0`)
     without double-printing on BBB/Cubieboard (where `/dev/console` is already
     `tty1`).
7. **Data partition & eMMC migration (`disk.go`, `migrate.go`, `internal/part/`):**
   - Probes `p4..p8` (or legacy `p3`) via raw 8 KiB `ReadAt` for an ext4
     superblock (`0x53 0xEF` at `1024+0x38`) whose `s_volume_name` (`1024+0x78`)
     equals `"DATA"`.
   - On first boot (no `DATA` partition yet):
     - `part.AppendMBRPartition` (`internal/part/mbr.go`) reads disk capacity
       via `BLKGETSIZE64`, validates the `0x55AA` MBR signature, writes a
       1 MiB-aligned Linux (`0x83`) entry in MBR slot 4 (offset `446+3*16`),
       and `fsync`s.
     - `part.AddKernelPartition` (`internal/part/blkpg_linux.go`) registers
       partition 4 with the live kernel via `ioctl(BLKPG)` with
       `BLKPG_ADD_PARTITION` — unlike `BLKRRPART`, `BLKPG` succeeds while `p1`
       and `p2` are already mounted.
     - Formats `/dev/<disk>p4` with `mkfs.ext4 -q -L DATA`.
   - Mounts `/data` (`ext4`, `MS_NOATIME|MS_NOSUID|MS_NODEV`); if the mount
     fails (e.g. after a power cut), runs `e2fsck -p <dev>` once and retries.
   - If `/boot/wat-migrate` exists (staged by `internal/flash`), copies `/data`
     files atomically (`.name.migrating` → `fsync` → `rename` → `syncDir`),
     remounts `/boot` RW (`MS_REMOUNT`), removes the marker and staged files,
     and remounts `/boot` RO.

---

## 5. PID 1 Process Management, Zombie Reaping & `syscall.Exec`

### Avoiding the `wait4(-1)` Trap (`internal/proc/proc.go`)
A naive PID 1 reaper calls `wait4(-1, &ws, WNOHANG, nil)` in a loop. In Go,
that **races with `os/exec`**: if the reaper collects a child started by
`exec.Cmd` before `cmd.Wait()` does, `cmd.Wait()` fails with `ECHILD` and loses
the exit status.

Instead, `internal/proc` solves this in two pieces:
1. Every external command (`mkfs.ext4`, `e2fsck`, `wpa_supplicant`, `hostapd`)
   goes through `proc.Start` / `proc.Wait` / `proc.CombinedOutput`, which
   registers the child PID in a `Table` protected by `startMu`.
2. `proc.Default().ReapLoop(ctx, "/proc", 1*time.Second)` scans numeric
   `/proc/<pid>/stat` entries (parsing after the last `')'` to handle spaces in
   `comm`), looking for `state == 'Z'` and `ppid == os.Getpid()`. Under
   `startMu.Lock()`, it skips any tracked PID and calls
   `syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)` **only** on untracked
   reparented zombies.

### Re-exec Without Losing PID 1 (`cmd/wa-transcriber/main.go`, `update.go`)
Both binary self-updates (D17) and `!reset`/unlink restarts call
`syscall.Exec(exe, os.Args, os.Environ())`:
- On startup, the factory binary (`/usr/bin/wa-transcriber`) runs the D17 boot
  gate (`bootstrapStep`) and `syscall.Exec`s a verified newer binary in
  `/data/bin/` while keeping **PID 1**.
- On restart, `restart()` always execs `-bootstrap` (`/usr/bin/wa-transcriber`)
  — never `os.Executable()` — so the boot gate always runs and can roll back a
  crashing `/data/bin` binary after 3 failed starts.

---

## 6. Watchdog, System Clock & Memory Budgets

### Hardware Watchdog (`internal/watchdog/watchdog.go`)
- Opens `/dev/watchdog` (`O_WRONLY`), immediately pets it with
  `unix.IoctlSetInt(fd, 0x80045705 /* WDIOC_KEEPALIVE */, 0)`, and repeats every
  **5 s** (well inside the 15 s hardware timeout of `bcm2835_wdt`/`omap_wdt`).
- On graceful shutdown (`ctx.Done()`), writes `'V'` (the Linux watchdog magic
  close byte) before closing so the board does not reboot unexpectedly. If the
  Go process deadlocks or hangs, petting stops and the SoC resets itself.

### Pure-Go SNTP & Kernel `STA_UNSYNC` (`internal/sntp/`, `internal/netmgr/clock_linux.go`)
Boards have no battery-backed RTC, so they boot in 1970 (breaking TLS and
WhatsApp). In init mode, `sntp.Run` queries `pool.ntp.org:123` and
`time.cloudflare.com:123` over UDP every **4 hours** (below Linux's ~8.8 hour
`NTP_PHASE_LIMIT` drift window):
1. `unix.ClockSettime(CLOCK_REALTIME, &ts)` steps the wall clock.
2. `unix.Adjtimex` clears `STA_UNSYNC` **and resets `Maxerror = 0` and
   `Esterror = 0`** (`ADJ_STATUS | ADJ_MAXERROR | ADJ_ESTERROR`) — without
   zeroing `Maxerror`/`Esterror`, the kernel's `second_overflow` handler
   re-asserts `STA_UNSYNC` one second later.
3. `netmgr.NTPSynced()` reads `unix.Adjtimex(&tx)` and returns
   `state != unix.TIME_ERROR && tx.Status&unix.STA_UNSYNC == 0`, gating
   `netmgr.WaitClock` before WhatsApp connects.

### Memory & RAM Logs (`cmd/wa-transcriber/main.go`, `internal/logbuf/`)
- `logbuf.MemTotal()` parses `MemTotal:` from `/proc/meminfo`.
- `setMemoryLimit` sets `debug.SetMemoryLimit` to 25% of RAM (clamped to
  32–256 MiB, unless `GOMEMLIMIT` is set), keeping 128–512 MiB boards out of
  the OOM killer.
- `logbuf.New` allocates an in-RAM ring buffer (~1% of RAM, 256 KiB–4 MiB)
  teeing to `os.Stderr`, avoiding SD card write wear from logs.

---

## 7. Pure-Go Networking ↔ Kernel (`internal/netmgr/`)

Every network control plane operation except the 802.11 WPA/RSN state machine
is implemented directly in Go against kernel interfaces:

| Function | Go Package | Kernel Mechanism |
|---|---|---|
| Interface & carrier discovery | `internal/netmgr/sysfs.go` | `/sys/class/net/<iface>/{device,carrier,wireless,phy80211}` (skips `lo` & virtual interfaces without `device` symlink; polled every 2 s) |
| Link up/down, IPv4 add/replace/del, default route | `internal/netmgr/netops/rtnetlink*.go` | `AF_NETLINK` (`NETLINK_ROUTE`): `RTM_NEWLINK` (`IFF_UP`), `RTM_NEWADDR` (`NLM_F_CREATE\|NLM_F_REPLACE`), `RTM_DELADDR`, `RTM_NEWROUTE` (`RT_TABLE_MAIN`); `AddrReplacePrimary` keeps unchanged IPs live (D16) |
| WiFi AP capability, client count, regdb reload | `internal/netmgr/netops/nl80211*.go` | `AF_NETLINK` (`NETLINK_GENERIC`, `"nl80211"`): `NL80211_CMD_GET_WIPHY` (`SPLIT_WIPHY_DUMP` → `NL80211_IFTYPE_AP`), `NL80211_CMD_GET_STATION`, `NL80211_CMD_RELOAD_REGDB` (126) |
| RFC 5227 link-local ARP probe | `internal/netmgr/netops/arp*.go` | `AF_PACKET` (`SOCK_RAW`, `ETH_P_ARP = 0x0806`), bound via `SockaddrLinklayer`, 2× 42-byte probes + `unix.Poll(POLLIN)` |
| DHCP client (Ethernet & WiFi) | `internal/netmgr/dhcpc/` | `udp4` `0.0.0.0:68` with `SO_REUSEADDR`, `SO_BROADCAST`, and `SO_BINDTODEVICE`; writes DNS atomically through `/etc/resolv.conf` → `/tmp/resolv.conf` |
| Setup-AP DHCP + captive DNS | `internal/netmgr/apsrv/` | `udp4` `:67` (`SO_REUSEADDR`, `SO_BROADCAST`, `SO_BINDTODEVICE`) + `udp4` `192.168.4.1:53` (`SO_REUSEADDR`) |
| mDNS responder, clash probing & DNS-SD peers | `internal/netmgr/mdns/` | `udp4` `0.0.0.0:5353` via `x/net/ipv4`: `IP_PKTINFO`, `IP_MULTICAST_LOOP`, per-interface `IP_ADD_MEMBERSHIP` (`224.0.0.251`), outgoing `ControlMessage.IfIndex`; RFC 6762 §8.1 probing + `_wat._tcp.local.` browsing |
| `wpa_supplicant` control & on-demand scan | `internal/netmgr/wpactrl.go`, `wifi.go`, `run.go` | `AF_UNIX` `SOCK_DGRAM` (`/tmp/wat-wpa-<pid>-<seq>.sock` → `/run/wat/wpa/<iface>`); requires `BR2_PACKAGE_WPA_SUPPLICANT_CTRL_IFACE=y`; `execRunner.Start` keeps a 2 KiB stdout/stderr tail for exit errors |

---

## 8. Block Devices, A/B Root Slots & eMMC Flashing

### Partition Layout (`layout: 2`)
```
[ MBR + raw SPL (BBB/Cubie) ] [ p1: /boot (FAT, ro) ] [ p2: root A (160M ext4, ro) ] [ p3: root B (160M ext4, ro) ] [ p4: /data (ext4, rw, created at 1st boot) ]
```

### A/B OS Image Updates (`internal/imageupdate/`, `cmd/wa-transcriber/remount_linux.go`)
1. **Slot identification (`slots.go`):** `stat("/")` gives the active root
   `st.Dev`; matching `/sys/class/block/*/dev` against `/etc/wat/image.json`
   (`slots: ["p2", "p3"]`) names `Current` and `Other` (`/dev/mmcblkXp{2,3}`).
   `ProbeSlot` inspects `Other`'s ext4 superblock (`0xEF53`, volume label, used
   inodes > 16) to tell a populated slot from `mkimage.sh`'s empty placeholder.
2. **Raw slot write & read-back (`service.go`):** Opens `Other` (`O_WRONLY`),
   streams the downloaded 160 MiB `rootfs.ext4` in 256 KiB chunks while hashing
   SHA-256, calls `f.Sync()`, then re-opens and reads the entire written
   partition back to confirm the flash didn't silently corrupt bytes.
3. **Atomic boot switch (`bootfile.go`, `remount_linux.go`):** Saves
   `/data/image-boot.json`, calls `unix.Mount("", "/boot", "", MS_REMOUNT|...)`
   to toggle `/boot` RW, atomically rewrites the single `root=/dev/...` token in
   `extlinux.conf` or `cmdline.txt` (temp file + `fsync` + `rename`), and
   remounts `/boot` RO. If the new slot fails to confirm within 3 boots, the boot
   gate flips `root=` back and reboots.

### SD-to-eMMC Flashing (`internal/flash/`, BeagleBone Black Only)
- **Target rule (`target.go`):** Scans whole disks in `/sys/class/block/*` (no
  `partition` file), excludes the running disk via `stat("/")` `st.Dev`,
  requires `device/type == "MMC"` (needed because OMAP's MMC driver reports
  `removable=0` for both SD and eMMC), rejects `removable == "1"`, and verifies
  via `/proc/self/mounts` that no partition on the target disk is mounted.
  *(Raspberry Pi 1/2 have no internal flash; Cubieboard 1 has raw MTD NAND
  rather than an `MMC` block device, so both remain SD-only.)*
- **Clone & stage (`clone.go`, `install.go`, `stage.go`):** Copies MBR + `p1` +
  `p2` + `p3` (never `DATA`) in 1 MiB chunks, verifies SHA-256 by read-back,
  calls `part.RereadTable` (`BLKRRPART` with `BLKPG` `DEL`+`ADD` fallback),
  mounts `<target>p1` RW at `/run/wat-stage`, stages `/data` into
  `wat-migrate.d/`, repoints `root=` to `mmcblk1p*`, writes `/wat-migrate`, and
  unmounts. BBB's hardware eMMC boot partitions (`mmcblk1boot{0,1}/force_ro`)
  are untouched because the AM335x ROM loads `MLO` from FAT `p1` in the main
  user area.

---

## 9. How Everything Stays Unit-Testable Without a Board

Every kernel boundary is isolated behind Linux-only files (`*_linux.go` paired
with `*_other.go` stubs) and small injectable hooks:
- `boot.Options` injects `Mounts`, `ProcDir`, `DevDir`, `SysDir`, `Mount`,
  `Unmount`, `CreateDataPart`, `ReloadRegDB`, `writeSysfs`, `IfUp`, `Spawn`,
  and `Reboot` — tests construct a temporary directory tree mimicking `/proc`,
  `/sys`, and `/dev`.
- `netops.Ops`, `netmgr.FS`, `netmgr.Runner`, `netmgr.WPACtrl`, `dhcpc` socket
  dialers, and `mdns.packetConn` are all interfaces/callbacks, enabling
  deterministic, race-checked unit tests (including a full in-memory multi-board
  virtual LAN in `internal/netmgr/mdns/lan_test.go`) on any Linux/macOS host
  with zero root privileges.

---

## 10. Quick Reference: Kernel Touchpoint Map

| Subsystem | Go Package | Kernel Interface / Path / Syscall |
|---|---|---|
| PID 1 detection | `internal/boot` | `os.Getpid()==1`, `mount("proc")`, `/proc/cmdline` |
| Crash recovery | `internal/boot` | `/dev/kmsg`, `sync(2)`, `reboot(LINUX_REBOOT_CMD_RESTART)` |
| Filesystem setup | `internal/boot` | `mount(2)`, `umount(2)`, `MS_REMOUNT`, `/proc/self/mountinfo` |
| Loopback & hostname | `internal/boot` | `SIOCGIFFLAGS`/`SIOCSIFFLAGS`, `sethostname(2)` |
| Board LEDs | `internal/boot` | `/sys/class/leds/*/{trigger,brightness}` |
| Post-rootfs WiFi fix | `internal/boot`, `netops` | `NL80211_CMD_RELOAD_REGDB` (126), `/sys/bus/usb/drivers_probe` |
| Consoles & HDMI | `internal/boot`, `wa` | `TCGETS`/`TCSETS`, `/dev/tty{1,S0,AMA0,GS0}`, `/sys/class/tty/console/active`, `/sys/kernel/config/usb_gadget`, `/sys/class/udc` |
| MBR & live partitions | `internal/part`, `boot`, `flash` | `BLKGETSIZE64`, `BLKPG` (`ADD`/`DEL`), `BLKRRPART`, `/sys/dev/block/*` |
| Zombie reaping & exec | `internal/proc`, `cmd` | `/proc/<pid>/stat`, `wait4(pid, WNOHANG)`, `execve` (`syscall.Exec`) |
| Hardware watchdog | `internal/watchdog` | `/dev/watchdog`, `WDIOC_KEEPALIVE` (`0x80045705`), `'V'` close |
| Clock sync | `internal/sntp`, `netmgr` | `clock_settime(CLOCK_REALTIME)`, `adjtimex(2)` (`STA_UNSYNC`) |
| Netlink & ARP | `internal/netmgr/netops` | `NETLINK_ROUTE`, `NETLINK_GENERIC`/`nl80211`, `AF_PACKET` (`ETH_P_ARP`) |
| DHCP, AP, mDNS, WPA | `internal/netmgr/{dhcpc,apsrv,mdns}` | `SO_BINDTODEVICE`, `SO_BROADCAST`, `IP_PKTINFO`, `IP_ADD_MEMBERSHIP`, `AF_UNIX` `SOCK_DGRAM` |
| A/B OTA & eMMC flash | `internal/imageupdate`, `flash` | `/sys/class/block/*`, `/proc/self/mounts`, `statfs(2)`, raw `/dev/mmcblk*` I/O |
| RAM & disk budgets | `cmd`, `internal/logbuf`, `update` | `/proc/meminfo` → `debug.SetMemoryLimit`, `statfs(2)` |
