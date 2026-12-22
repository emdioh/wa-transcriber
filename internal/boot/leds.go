package boot

import (
	"os"
	"path/filepath"
	"strings"
)

// configureLEDs turns off all software-controlled board LEDs under
// <SysDir>/class/leds/* by default so blinking triggers (such as the
// Cubieboard's green heartbeat LED or the BeagleBone Black's user LEDs) stay
// quiet on an always-on appliance. Setting leds=on in wat.txt leaves them
// untouched.
func (o Options) configureLEDs() {
	if o.ledsEnabledInWat() {
		o.Log.Info("board LEDs left enabled by wat.txt")
		return
	}
	ledsDir := filepath.Join(o.SysDir, "class", "leds")
	entries, err := os.ReadDir(ledsDir)
	if err != nil {
		o.Log.Debug("no sysfs LEDs directory", "path", ledsDir, "err", err)
		return
	}
	turnedOff := 0
	for _, entry := range entries {
		ledDir := filepath.Join(ledsDir, entry.Name())
		// Clear any active trigger (e.g. heartbeat, mmc0) BEFORE zeroing
		// brightness so the kernel does not immediately turn the LED back on.
		triggerPath := filepath.Join(ledDir, "trigger")
		if _, err := os.Stat(triggerPath); err == nil {
			if err := o.writeSysfs(triggerPath, "none"); err != nil {
				o.Log.Debug("cannot clear LED trigger", "led", entry.Name(), "err", err)
			}
		}
		brightnessPath := filepath.Join(ledDir, "brightness")
		if _, err := os.Stat(brightnessPath); err == nil {
			if err := o.writeSysfs(brightnessPath, "0"); err != nil {
				o.Log.Debug("cannot zero LED brightness", "led", entry.Name(), "err", err)
				continue
			}
			turnedOff++
		}
	}
	if turnedOff > 0 {
		o.Log.Info("board LEDs turned off", "count", turnedOff)
	}
}

func (o Options) ledsEnabledInWat() bool {
	if o.WatFile == "" {
		return false
	}
	b, err := o.ReadFile(o.WatFile)
	if err != nil {
		return false
	}
	raw, ok := watValue(b, "leds")
	if !ok || raw == "" {
		return false
	}
	switch strings.ToLower(raw) {
	case "on":
		return true
	case "off":
		return false
	default:
		o.Log.Warn("unknown leds= in wat.txt, turning board LEDs off", "value", raw, "want", "off or on")
		return false
	}
}
