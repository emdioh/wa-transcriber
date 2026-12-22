package boot

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestConfigureLEDsTurnsOffAllByDefault(t *testing.T) {
	m := newFakeMachine(t)
	o := m.options().withDefaults()

	ledsDir := filepath.Join(m.sysDir, "class", "leds")
	// Real sysfs exposes LEDs as symlinks into /sys/devices/...
	realGreen := filepath.Join(m.sysDir, "devices", "platform", "leds", "cubieboard:green:usr")
	writeFile(t, filepath.Join(realGreen, "trigger"), []byte("none [heartbeat] mmc0\n"))
	writeFile(t, filepath.Join(realGreen, "brightness"), []byte("255\n"))
	if err := os.MkdirAll(ledsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realGreen, filepath.Join(ledsDir, "cubieboard:green:usr")); err != nil {
		t.Fatal(err)
	}

	// Direct directory entry with brightness only (no trigger file).
	blueDir := filepath.Join(ledsDir, "cubieboard:blue:usr")
	writeFile(t, filepath.Join(blueDir, "brightness"), []byte("1\n"))

	var ops []string
	o.writeSysfs = func(path, value string) error {
		ops = append(ops, filepath.Base(filepath.Dir(path))+"/"+filepath.Base(path)+"="+value)
		return writeSysfsFile(path, value)
	}

	o.configureLEDs()

	want := []string{
		"cubieboard:blue:usr/brightness=0",
		"cubieboard:green:usr/trigger=none",
		"cubieboard:green:usr/brightness=0",
	}
	if !reflect.DeepEqual(ops, want) {
		t.Fatalf("LED sysfs ops = %v, want %v", ops, want)
	}
	if got := string(mustRead(t, filepath.Join(realGreen, "trigger"))); got != "none\n" && got[:4] != "none" {
		t.Fatalf("green trigger = %q", got)
	}
	if got := string(mustRead(t, filepath.Join(realGreen, "brightness"))); got[0] != '0' {
		t.Fatalf("green brightness = %q", got)
	}
}

func TestConfigureLEDsRespectsWatTxtOn(t *testing.T) {
	m := newFakeMachine(t)
	watPath := filepath.Join(m.dir, "wat.txt")
	writeFile(t, watPath, []byte("leds=on\n"))
	o := m.options().withDefaults()
	o.WatFile = watPath

	ledDir := filepath.Join(m.sysDir, "class", "leds", "cubieboard:green:usr")
	writeFile(t, filepath.Join(ledDir, "trigger"), []byte("heartbeat\n"))
	writeFile(t, filepath.Join(ledDir, "brightness"), []byte("255\n"))

	called := false
	o.writeSysfs = func(string, string) error {
		called = true
		return nil
	}

	o.configureLEDs()

	if called {
		t.Fatal("expected LEDs to stay untouched when wat.txt has leds=on")
	}
}

func TestConfigureLEDsRunsDuringSetup(t *testing.T) {
	m := newFakeMachine(t)
	o := m.options()
	writeFile(t, m.mounts, append(mustRead(t, m.mounts), []byte("91 1 179:4 / /data rw - ext4 /dev/mmcblk0p4 rw\n")...))
	writeFile(t, filepath.Join(m.devDir, "mmcblk0p1"), fatImage())

	ledDir := filepath.Join(m.sysDir, "class", "leds", "cubieboard:green:usr")
	writeFile(t, filepath.Join(ledDir, "trigger"), []byte("heartbeat\n"))
	writeFile(t, filepath.Join(ledDir, "brightness"), []byte("255\n"))

	var ops []string
	o.writeSysfs = func(path, value string) error {
		ops = append(ops, filepath.Base(filepath.Dir(path))+"/"+filepath.Base(path)+"="+value)
		return nil
	}

	if err := Setup(context.Background(), o); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	want := []string{
		"cubieboard:green:usr/trigger=none",
		"cubieboard:green:usr/brightness=0",
	}
	if !reflect.DeepEqual(ops, want) {
		t.Fatalf("Setup LED ops = %v, want %v", ops, want)
	}
}
