package imageupdate

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

// fakeExt4Image builds a minimal 4 KB image with a primary ext4 superblock at
// offset 1024 carrying the given inode counts and volume label.
func fakeExt4Image(inodes, freeInodes uint32, label string) []byte {
	buf := make([]byte, 4096)
	sb := buf[ext4SuperblockOffset:]
	binary.LittleEndian.PutUint32(sb[ext4OffInodesCount:ext4OffInodesCount+4], inodes)
	binary.LittleEndian.PutUint32(sb[ext4OffFreeInodesCount:ext4OffFreeInodesCount+4], freeInodes)
	binary.LittleEndian.PutUint16(sb[ext4OffMagic:ext4OffMagic+2], ext4Magic)
	copy(sb[ext4OffVolumeName:ext4OffVolumeName+ext4VolumeNameLen], label)
	return buf
}

func TestProbeSlot(t *testing.T) {
	dir := t.TempDir()

	writeFile := func(name string, data []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("empty path", func(t *testing.T) {
		if got := ProbeSlot(""); got != (SlotProbe{}) {
			t.Fatalf("ProbeSlot(\"\") = %+v, want zero", got)
		}
	})

	t.Run("missing device", func(t *testing.T) {
		if got := ProbeSlot(filepath.Join(dir, "missing")); got != (SlotProbe{}) {
			t.Fatalf("missing device = %+v, want zero", got)
		}
	})

	t.Run("unreadable path", func(t *testing.T) {
		// A directory always fails io.ReadFull regardless of euid.
		if got := ProbeSlot(dir); got != (SlotProbe{}) {
			t.Fatalf("directory = %+v, want zero", got)
		}
		if os.Geteuid() != 0 {
			p := writeFile("noperm", fakeExt4Image(40960, 40000, "wat-root-a"))
			if err := os.Chmod(p, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(p, 0o644) })
			if got := ProbeSlot(p); got != (SlotProbe{}) {
				t.Fatalf("chmod 0000 = %+v, want zero", got)
			}
		}
	})

	t.Run("short file", func(t *testing.T) {
		p := writeFile("short", make([]byte, 1024))
		if got := ProbeSlot(p); got != (SlotProbe{}) {
			t.Fatalf("short file = %+v, want zero", got)
		}
	})

	t.Run("zeroed file", func(t *testing.T) {
		p := writeFile("zeroed", make([]byte, 4096))
		if got := ProbeSlot(p); got != (SlotProbe{}) {
			t.Fatalf("zeroed file = %+v, want zero", got)
		}
	})

	t.Run("non-ext4 file", func(t *testing.T) {
		data := bytes.Repeat([]byte("FAT32-NOT-EXT4!!"), 256)
		p := writeFile("non-ext4", data)
		if got := ProbeSlot(p); got != (SlotProbe{}) {
			t.Fatalf("non-ext4 = %+v, want zero", got)
		}
	})

	t.Run("corrupt inode counts", func(t *testing.T) {
		pZero := writeFile("zero-inodes", fakeExt4Image(0, 0, "wat-root-b"))
		if got := ProbeSlot(pZero); !got.Ext4 || got.Populated || got.UsedInodes != 0 {
			t.Fatalf("zero inodes = %+v, want Ext4=true Populated=false", got)
		}
		pBad := writeFile("free-gt-total", fakeExt4Image(100, 200, "wat-root-b"))
		if got := ProbeSlot(pBad); !got.Ext4 || got.Populated || got.UsedInodes != 0 {
			t.Fatalf("free > total = %+v, want Ext4=true Populated=false", got)
		}
	})

	t.Run("empty ext4 placeholder", func(t *testing.T) {
		for _, used := range []uint32{10, 11, 12, ext4MaxEmptyInodes} {
			p := writeFile("empty-"+strconv.FormatUint(uint64(used), 10),
				fakeExt4Image(40960, 40960-used, "wat-root-b"))
			got := ProbeSlot(p)
			want := SlotProbe{Ext4: true, Populated: false, Label: "wat-root-b", UsedInodes: used}
			if got != want {
				t.Fatalf("used=%d: got %+v, want %+v", used, got, want)
			}
		}
	})

	t.Run("populated ext4 labels", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			label string
			used  uint32
		}{
			{"root A", "wat-root-a", 960},
			{"root B", "wat-root-b", 480},
			{"max 16-byte label", "0123456789abcdef", 64},
			{"unlabeled", "", ext4MaxEmptyInodes + 1},
		} {
			p := writeFile("pop-"+tc.name, fakeExt4Image(40960, 40960-tc.used, tc.label))
			got := ProbeSlot(p)
			want := SlotProbe{Ext4: true, Populated: true, Label: tc.label, UsedInodes: tc.used}
			if got != want {
				t.Fatalf("%s: got %+v, want %+v", tc.name, got, want)
			}
		}
	})
}

func TestProbeSlotRealMke2fs(t *testing.T) {
	mke2fs, err := exec.LookPath("mke2fs")
	if err != nil {
		if _, serr := os.Stat("/usr/sbin/mke2fs"); serr == nil {
			mke2fs = "/usr/sbin/mke2fs"
		} else {
			t.Skip("mke2fs not available")
		}
	}
	dir := t.TempDir()

	// Empty root B placeholder created with the exact flags os/mkimage.sh uses.
	emptyDir := filepath.Join(dir, "empty")
	if err := os.Mkdir(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	emptyImg := filepath.Join(dir, "rootfs-b.ext4")
	out, err := exec.Command(mke2fs, "-q", "-F", "-t", "ext4", "-L", "wat-root-b",
		"-d", emptyDir, "-E", "root_owner=0:0", emptyImg, "4M").CombinedOutput()
	if err != nil {
		t.Fatalf("mke2fs empty: %v: %s", err, out)
	}
	gotEmpty := ProbeSlot(emptyImg)
	if !gotEmpty.Ext4 || gotEmpty.Populated || gotEmpty.Label != "wat-root-b" {
		t.Fatalf("real empty mke2fs image: got %+v, want Ext4=true Populated=false Label=wat-root-b", gotEmpty)
	}

	// Populated root filesystem image.
	popDir := filepath.Join(dir, "pop")
	if err := os.Mkdir(popDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		if err := os.WriteFile(filepath.Join(popDir, "file-"+strconv.Itoa(i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	popImg := filepath.Join(dir, "rootfs-a.ext4")
	out, err = exec.Command(mke2fs, "-q", "-F", "-t", "ext4", "-L", "wat-root-a",
		"-d", popDir, "-E", "root_owner=0:0", popImg, "4M").CombinedOutput()
	if err != nil {
		t.Fatalf("mke2fs populated: %v: %s", err, out)
	}
	gotPop := ProbeSlot(popImg)
	if !gotPop.Ext4 || !gotPop.Populated || gotPop.Label != "wat-root-a" || gotPop.UsedInodes <= ext4MaxEmptyInodes {
		t.Fatalf("real populated mke2fs image: got %+v, want Ext4=true Populated=true Label=wat-root-a", gotPop)
	}
}

func TestStatusProbesInactiveSlot(t *testing.T) {
	t.Run("missing other device", func(t *testing.T) {
		d := newFakeDevice(t)
		if err := os.Remove(d.part("mmcblk0p3")); err != nil {
			t.Fatal(err)
		}
		st := d.service().Status()
		if !st.Ready || st.OtherPresent || st.OtherVersion != "" || st.OtherLabel != "" || st.Bootable || st.CanRollback {
			t.Fatalf("missing other device: %+v", st)
		}
	})

	t.Run("zeroed non-ext4 other slot", func(t *testing.T) {
		d := newFakeDevice(t)
		if err := os.WriteFile(d.part("mmcblk0p3"), make([]byte, 4096), 0o644); err != nil {
			t.Fatal(err)
		}
		st := d.service().Status()
		if !st.Ready || st.OtherPresent || st.OtherVersion != "" || st.OtherLabel != "" || st.Bootable {
			t.Fatalf("zeroed other slot: %+v", st)
		}
	})

	t.Run("empty ext4 placeholder (mkimage rootfs-b)", func(t *testing.T) {
		d := newFakeDevice(t)
		if err := os.WriteFile(d.part("mmcblk0p3"), fakeExt4Image(40960, 40948, "wat-root-b"), 0o644); err != nil {
			t.Fatal(err)
		}
		st := d.service().Status()
		if !st.Ready || st.Slot != "A" || st.OtherSlot != "B" {
			t.Fatalf("slots: %+v", st)
		}
		if st.OtherPresent || st.Bootable || st.CanRollback || st.OtherVersion != "" {
			t.Fatalf("empty ext4 placeholder reported installed image: %+v", st)
		}
		if st.OtherLabel != "wat-root-b" {
			t.Fatalf("OtherLabel = %q, want wat-root-b", st.OtherLabel)
		}
	})

	t.Run("hand-switched to slot B with populated slot A", func(t *testing.T) {
		d := newFakeDevice(t, "mmcblk0p3")
		d.writeBootFile("mmcblk0p3")
		if err := os.WriteFile(d.part("mmcblk0p2"), fakeExt4Image(40960, 40000, "wat-root-a"), 0o644); err != nil {
			t.Fatal(err)
		}
		st := d.service().Status()
		if !st.Ready || st.Slot != "B" || st.OtherSlot != "A" {
			t.Fatalf("slots: %+v", st)
		}
		if !st.OtherPresent || st.OtherVersion != "" || st.OtherLabel != "wat-root-a" {
			t.Fatalf("populated slot A without image-boot.json: %+v", st)
		}
		if st.Bootable || st.CanRollback {
			t.Fatalf("unverified hand-switched slot should not claim Bootable/CanRollback: %+v", st)
		}
	})

	t.Run("running slot A with populated slot B", func(t *testing.T) {
		d := newFakeDevice(t)
		if err := os.WriteFile(d.part("mmcblk0p3"), fakeExt4Image(40960, 40200, "wat-root-b"), 0o644); err != nil {
			t.Fatal(err)
		}
		st := d.service().Status()
		if !st.Ready || !st.OtherPresent || st.OtherVersion != "" || st.OtherLabel != "wat-root-b" {
			t.Fatalf("populated slot B without image-boot.json: %+v", st)
		}
	})

	t.Run("corrupt image-boot.json still probes populated slot", func(t *testing.T) {
		d := newFakeDevice(t, "mmcblk0p3")
		if err := os.WriteFile(d.part("mmcblk0p2"), fakeExt4Image(40960, 40000, "wat-root-a"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bootStatePath(d.layout.DataDir), []byte("{corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		st := d.service().Status()
		if !st.OtherPresent || st.OtherVersion != "" || st.OtherLabel != "wat-root-a" {
			t.Fatalf("corrupt boot state should fall back to probe: %+v", st)
		}
	})

	t.Run("recorded version in image-boot.json takes precedence over probe", func(t *testing.T) {
		// Pending version on B (with populated ext4 on B).
		d := newFakeDevice(t)
		if err := os.WriteFile(d.part("mmcblk0p3"), fakeExt4Image(40960, 40000, "wat-root-b"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := SaveBoot(d.layout.DataDir, &BootState{
			Schema: 1,
			Pending: &BootSlot{
				Side:   "B",
				Path:   d.part("mmcblk0p3"),
				Image:  "v1.2.0",
				SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			},
		}); err != nil {
			t.Fatal(err)
		}
		st := d.service().Status()
		if !st.Bootable || !st.OtherPresent || st.OtherVersion != "v1.2.0" || st.OtherLabel != "wat-root-b" {
			t.Fatalf("recorded pending version: %+v", st)
		}

		// Previous version on A after booting into B (with populated ext4 on A).
		d2 := newFakeDevice(t, "mmcblk0p3")
		if err := os.WriteFile(d2.part("mmcblk0p2"), fakeExt4Image(40960, 40000, "wat-root-a"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := SaveBoot(d2.layout.DataDir, &BootState{
			Schema:   1,
			Pending:  &BootSlot{Side: "B", Path: d2.part("mmcblk0p3"), Image: "v1.2.0", Confirmed: true},
			Previous: &BootSlot{Side: "A", Path: d2.part("mmcblk0p2"), Image: "v1.1.0"},
		}); err != nil {
			t.Fatal(err)
		}
		st2 := d2.service().Status()
		if st2.Bootable || !st2.OtherPresent || st2.OtherVersion != "v1.1.0" || st2.OtherLabel != "wat-root-a" || !st2.CanRollback {
			t.Fatalf("recorded previous version: %+v", st2)
		}
	})

	t.Run("Switch and Rollback record slot versions", func(t *testing.T) {
		d := newFakeDevice(t)
		body, sum := image(4096)
		svc := d.service()
		svc.CurrentVersion = "v1.0.0"
		if _, err := svc.Install(context.Background(), bytes.NewReader(body), int64(len(body)), sum); err != nil {
			t.Fatal(err)
		}
		if err := svc.Switch("v1.1.0"); err != nil {
			t.Fatal(err)
		}
		st := svc.Status()
		if !st.Bootable || !st.OtherPresent || st.OtherVersion != "v1.1.0" {
			t.Fatalf("status after Switch: %+v", st)
		}

		// Simulate reboot into B.
		d.root = "mmcblk0p3"
		d.layout.Root = d.part("mmcblk0p3")
		d.writeSys()
		svc = d.service()
		svc.CurrentVersion = "v1.1.0"
		st = svc.Status()
		if !st.CanRollback || !st.OtherPresent || st.OtherVersion != "v1.0.0" {
			t.Fatalf("status on B after Switch: %+v", st)
		}

		if err := svc.Rollback(); err != nil {
			t.Fatal(err)
		}
		st = svc.Status()
		if !st.OtherPresent || st.OtherVersion != "v1.0.0" {
			t.Fatalf("status on B after Rollback: %+v", st)
		}
		d.root = "mmcblk0p2"
		d.layout.Root = d.part("mmcblk0p2")
		d.writeSys()
		st = d.service().Status()
		if !st.CanRollback || !st.OtherPresent || st.OtherVersion != "v1.1.0" {
			t.Fatalf("status back on A after Rollback: %+v", st)
		}
	})
}
