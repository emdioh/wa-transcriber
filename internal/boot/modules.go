package boot

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// USB kernel module autoloading and post-rootfs re-probing for init mode.
//
// On the barebones appliance images all WiFi and watchdog drivers are built
// into the kernel (=y) with no initramfs, so the kernel probes USB dongles and
// cfg80211 before mounting the root filesystem. Drivers that call
// request_firmware during probe() (rtl8xxxu, mt76x2u) fail with -ENOENT and
// leave their USB interface unbound, and cfg80211 misses regulatory.db. Once
// PID 1 runs (so / and /lib/firmware are mounted), reloadRegDB and
// reprobeUnboundUSB ask the kernel to load regulatory.db and re-probe any
// unbound USB interfaces via /sys/bus/usb/drivers_probe.

// reloadRegDB asks cfg80211 to re-read /lib/firmware/regulatory.db now that
// the root filesystem is mounted. Best-effort: kernels without cfg80211 or
// unprivileged test environments log at Debug and continue.
func (o Options) reloadRegDB() {
	if o.ReloadRegDB == nil {
		return
	}
	if err := o.ReloadRegDB(); err != nil {
		o.Log.Debug("cfg80211 regulatory.db reload skipped", "err", err)
		return
	}
	o.Log.Info("cfg80211 regulatory.db reloaded")
}

// coldplugUSB loads kernel modules for present USB devices (modular kernels)
// and triggers a sysfs drivers_probe for any USB interfaces left unbound after
// pre-rootfs firmware load failures (built-in =y drivers).
func (o Options) coldplugUSB(ctx context.Context) {
	o.loadUSBModaliases(ctx)
	o.reprobeUnboundUSB(ctx)
}

// loadUSBModaliases reads every non-empty modalias file under
// <SysDir>/bus/usb/devices/*/modalias, deduplicates the aliases, and asks
// modprobe to load the matching kernel module for each. If modprobe is not
// installed (exec.ErrNotFound), it stops early because drivers are built-in.
func (o Options) loadUSBModaliases(ctx context.Context) {
	pattern := filepath.Join(o.SysDir, "bus", "usb", "devices", "*", "modalias")
	paths, err := filepath.Glob(pattern)
	if err != nil {
		o.Log.Warn("cannot scan USB modalias files", "pattern", pattern, "err", err)
		return
	}
	seen := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		if ctx.Err() != nil {
			return
		}
		b, err := o.ReadFile(p)
		if err != nil {
			o.Log.Debug("cannot read USB modalias", "path", p, "err", err)
			continue
		}
		alias := strings.TrimSpace(string(b))
		if alias == "" {
			continue
		}
		if _, dup := seen[alias]; dup {
			continue
		}
		seen[alias] = struct{}{}
		if err := o.Run(ctx, "", "modprobe", "-b", "-q", alias); err != nil {
			if errors.Is(err, exec.ErrNotFound) {
				o.Log.Debug("drivers built-in, no modprobe")
				return
			}
			o.Log.Debug("USB modalias not loaded", "modalias", alias, "err", err)
			continue
		}
		o.Log.Info("USB kernel module probed", "modalias", alias)
	}
}

// reprobeUnboundUSB writes each unbound USB interface name (e.g. "1-1.2:1.0")
// to <SysDir>/bus/usb/drivers_probe so built-in USB drivers whose initial
// probe failed before /lib/firmware was mounted re-probe now that / is ready.
// Already-bound interfaces (which have a "driver" symlink) are skipped, making
// this idempotent across re-execs.
func (o Options) reprobeUnboundUSB(ctx context.Context) {
	probePath := filepath.Join(o.SysDir, "bus", "usb", "drivers_probe")
	if _, err := os.Stat(probePath); err != nil {
		o.Log.Debug("USB drivers_probe not available", "path", probePath, "err", err)
		return
	}
	pattern := filepath.Join(o.SysDir, "bus", "usb", "devices", "*", "modalias")
	paths, err := filepath.Glob(pattern)
	if err != nil {
		o.Log.Warn("cannot scan USB interfaces for reprobe", "pattern", pattern, "err", err)
		return
	}
	for _, p := range paths {
		if ctx.Err() != nil {
			return
		}
		ifaceDir := filepath.Dir(p)
		iface := filepath.Base(ifaceDir)
		// Only USB interfaces (<bus>-<port>:<cfg>.<iface>) bind to interface
		// drivers; skip root hubs and parent device nodes.
		if !strings.Contains(iface, ":") {
			continue
		}
		// Skip interfaces that already have a driver bound.
		if _, err := os.Lstat(filepath.Join(ifaceDir, "driver")); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			o.Log.Debug("cannot inspect USB interface driver", "iface", iface, "err", err)
			continue
		}
		if err := o.writeSysfs(probePath, iface); err != nil {
			o.Log.Debug("USB interface reprobe returned error", "iface", iface, "err", err)
			continue
		}
		o.Log.Info("USB interface reprobed", "iface", iface)
	}
}

func writeSysfsFile(path, value string) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(value)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// registerHotplug writes Options.HotplugHelper (default /sbin/mdev) to
// <ProcDir>/sys/kernel/hotplug when both exist, so USB dongles plugged in
// after boot also get their module loaded via MODALIAS. Best-effort: kernels
// without CONFIG_UEVENT_HELPER do not expose the sysctl file.
func (o Options) registerHotplug() {
	if o.HotplugHelper == "" {
		return
	}
	info, err := os.Stat(o.HotplugHelper)
	if err != nil || info.IsDir() {
		o.Log.Debug("hotplug helper not available", "helper", o.HotplugHelper)
		return
	}
	hotplugPath := filepath.Join(o.ProcDir, "sys", "kernel", "hotplug")
	if _, err := os.Stat(hotplugPath); err != nil {
		o.Log.Debug("kernel hotplug sysctl not available", "path", hotplugPath, "err", err)
		return
	}
	f, err := os.OpenFile(hotplugPath, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		o.Log.Warn("cannot open kernel hotplug sysctl", "path", hotplugPath, "err", err)
		return
	}
	_, writeErr := f.WriteString(o.HotplugHelper + "\n")
	closeErr := f.Close()
	if writeErr != nil {
		o.Log.Warn("cannot register hotplug helper", "path", hotplugPath, "helper", o.HotplugHelper, "err", writeErr)
		return
	}
	if closeErr != nil {
		o.Log.Warn("cannot close kernel hotplug sysctl", "path", hotplugPath, "helper", o.HotplugHelper, "err", closeErr)
		return
	}
	o.Log.Info("hotplug helper registered", "helper", o.HotplugHelper)
}
