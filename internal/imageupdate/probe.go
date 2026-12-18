package imageupdate

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
)

const (
	// ext4SuperblockOffset is where the primary ext2/ext3/ext4 superblock
	// begins on disk, immediately after the 1024-byte boot sector.
	ext4SuperblockOffset = 1024
	// ext4ProbeSize is one 2 KB read from offset 0 covering the boot sector
	// and the full 1024-byte primary superblock.
	ext4ProbeSize = 2048

	// Offsets inside struct ext4_super_block (little-endian).
	ext4OffInodesCount     = 0x00 // __le32 s_inodes_count
	ext4OffFreeInodesCount = 0x10 // __le32 s_free_inodes_count
	ext4OffMagic           = 0x38 // __le16 s_magic
	ext4OffVolumeName      = 0x78 // char s_volume_name[16]
	ext4VolumeNameLen      = 16

	ext4Magic = 0xEF53

	// ext4MaxEmptyInodes is the ceiling on allocated inodes in an empty ext4
	// filesystem like the rootfs-b.ext4 placeholder os/mkimage.sh formats with
	// mke2fs: 10 reserved inodes (1..10), lost+found (11), and optional
	// special inodes such as e2fsprogs 1.47's orphan_file (12). A real rootfs
	// carries hundreds or thousands of inodes.
	ext4MaxEmptyInodes = 16
)

// SlotProbe is what a 2 KB superblock read of a root partition found.
type SlotProbe struct {
	// Ext4 is true when the partition carries an ext4 superblock (magic 0xEF53
	// at offset 1024+0x38).
	Ext4 bool
	// Populated is true when the ext4 filesystem holds more than the empty
	// placeholder os/mkimage.sh formats for root B.
	Populated bool
	// Label is the volume label (s_volume_name at offset 1024+0x78, up to 16
	// bytes, NUL-trimmed).
	Label string
	// UsedInodes is s_inodes_count - s_free_inodes_count when the superblock
	// has plausible inode counts.
	UsedInodes uint32
}

// ProbeSlot reads the first 2 KB of path (a root partition device or a temp
// file in a test) and inspects the ext4 superblock to distinguish an empty
// slot from a populated root filesystem. Missing, unreadable, short, or
// non-ext4 inputs return the zero SlotProbe.
func ProbeSlot(path string) SlotProbe {
	if path == "" {
		return SlotProbe{}
	}
	f, err := os.Open(path)
	if err != nil {
		return SlotProbe{}
	}
	defer f.Close()
	var buf [ext4ProbeSize]byte
	if _, err := io.ReadFull(f, buf[:]); err != nil {
		return SlotProbe{}
	}
	return parseExt4Superblock(buf[ext4SuperblockOffset:])
}

func parseExt4Superblock(sb []byte) SlotProbe {
	if len(sb) < ext4OffVolumeName+ext4VolumeNameLen {
		return SlotProbe{}
	}
	if binary.LittleEndian.Uint16(sb[ext4OffMagic:ext4OffMagic+2]) != ext4Magic {
		return SlotProbe{}
	}
	raw := sb[ext4OffVolumeName : ext4OffVolumeName+ext4VolumeNameLen]
	if i := bytes.IndexByte(raw, 0); i >= 0 {
		raw = raw[:i]
	}
	p := SlotProbe{
		Ext4:  true,
		Label: string(raw),
	}
	inodes := binary.LittleEndian.Uint32(sb[ext4OffInodesCount : ext4OffInodesCount+4])
	freeInodes := binary.LittleEndian.Uint32(sb[ext4OffFreeInodesCount : ext4OffFreeInodesCount+4])
	if inodes > 0 && freeInodes <= inodes {
		p.UsedInodes = inodes - freeInodes
		p.Populated = p.UsedInodes > ext4MaxEmptyInodes
	}
	return p
}
