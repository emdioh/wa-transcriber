//go:build linux

package netops

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

func (o *linuxOps) StationCount(ifname string) (int, error) {
	iface, err := net.InterfaceByName(ifname)
	if err != nil {
		return 0, fmt.Errorf("netops: station count %q: %w", ifname, err)
	}

	fd, err := openNetlinkSocket(unix.NETLINK_GENERIC)
	if err != nil {
		return 0, fmt.Errorf("netops: station count %q: %w", ifname, err)
	}
	defer unix.Close(fd)

	familyID, err := o.resolveGenlFamily(fd, nl80211FamilyName)
	if err != nil {
		return 0, fmt.Errorf("netops: station count %q: resolve nl80211 family: %w", ifname, err)
	}

	seq := o.nextSeq()
	req := encodeNL80211GetStationDump(familyID, iface.Index, seq)
	if err := sendNetlink(fd, req); err != nil {
		return 0, fmt.Errorf("netops: station count %q: send GET_STATION: %w", ifname, err)
	}

	buf := make([]byte, 65536)
	total := 0
	for {
		n, err := recvNetlink(fd, buf)
		if err != nil {
			return 0, fmt.Errorf("netops: station count %q: recv GET_STATION: %w", ifname, err)
		}
		msgs, err := parseNLMessages(buf[:n])
		if err != nil {
			return 0, err
		}
		cnt, done, errno, err := parseNL80211StationDump(msgs, familyID, seq)
		if err != nil {
			return 0, err
		}
		total += cnt
		if errno != 0 {
			return 0, fmt.Errorf("netops: station count %q: %w", ifname, unix.Errno(errno))
		}
		if done {
			return total, nil
		}
	}
}

func (o *linuxOps) SupportsAP(ifname string) (bool, error) {
	iface, err := net.InterfaceByName(ifname)
	if err != nil {
		return false, fmt.Errorf("netops: supports AP %q: %w", ifname, err)
	}

	fd, err := openNetlinkSocket(unix.NETLINK_GENERIC)
	if err != nil {
		return false, fmt.Errorf("netops: supports AP %q: %w", ifname, err)
	}
	defer unix.Close(fd)

	familyID, err := o.resolveGenlFamily(fd, nl80211FamilyName)
	if err != nil {
		return false, fmt.Errorf("netops: supports AP %q: resolve nl80211 family: %w", ifname, err)
	}

	seq := o.nextSeq()
	req := encodeNL80211GetWiphy(familyID, iface.Index, seq)
	if err := sendNetlink(fd, req); err != nil {
		return false, fmt.Errorf("netops: supports AP %q: send GET_WIPHY: %w", ifname, err)
	}

	buf := make([]byte, 65536)
	anyFound := false
	anySupported := false
	for {
		n, err := recvNetlink(fd, buf)
		if err != nil {
			return false, fmt.Errorf("netops: supports AP %q: recv GET_WIPHY: %w", ifname, err)
		}
		msgs, err := parseNLMessages(buf[:n])
		if err != nil {
			return false, err
		}
		sup, found, done, errno, err := parseNL80211WiphyDump(msgs, familyID, seq)
		if err != nil {
			return false, err
		}
		if found {
			anyFound = true
			if sup {
				anySupported = true
			}
		}
		if errno != 0 {
			return false, fmt.Errorf("netops: supports AP %q: %w", ifname, unix.Errno(errno))
		}
		if done {
			if !anyFound {
				return false, fmt.Errorf("netops: supports AP %q: NL80211_ATTR_SUPPORTED_IFTYPES missing", ifname)
			}
			return anySupported, nil
		}
	}
}

func (o *linuxOps) resolveGenlFamily(fd int, name string) (uint16, error) {
	seq := o.nextSeq()
	req := encodeGenlGetFamily(name, seq)
	if err := sendNetlink(fd, req); err != nil {
		return 0, err
	}

	buf := make([]byte, 8192)
	for {
		n, err := recvNetlink(fd, buf)
		if err != nil {
			return 0, err
		}
		msgs, err := parseNLMessages(buf[:n])
		if err != nil {
			return 0, err
		}
		id, found, errno, err := parseGenlFamilyID(msgs, seq)
		if err != nil {
			return 0, err
		}
		if found {
			if errno != 0 {
				return 0, unix.Errno(errno)
			}
			return id, nil
		}
	}
}

// ReloadRegDB asks the kernel's cfg80211 subsystem (via NL80211_CMD_RELOAD_REGDB)
// to re-read /lib/firmware/regulatory.db. Built-in cfg80211 (=y) probes before
// the root filesystem is mounted on barebones images, so calling this once
// userspace starts loads the real regulatory database.
func ReloadRegDB() error {
	o := &linuxOps{}
	fd, err := openNetlinkSocket(unix.NETLINK_GENERIC)
	if err != nil {
		return fmt.Errorf("netops: reload regdb: %w", err)
	}
	defer unix.Close(fd)

	familyID, err := o.resolveGenlFamily(fd, nl80211FamilyName)
	if err != nil {
		return fmt.Errorf("netops: reload regdb: resolve nl80211 family: %w", err)
	}

	seq := o.nextSeq()
	req := encodeNL80211ReloadRegDB(familyID, seq)
	if err := sendNetlink(fd, req); err != nil {
		return fmt.Errorf("netops: reload regdb: send RELOAD_REGDB: %w", err)
	}

	buf := make([]byte, 8192)
	for {
		n, err := recvNetlink(fd, buf)
		if err != nil {
			return fmt.Errorf("netops: reload regdb: recv ack: %w", err)
		}
		msgs, err := parseNLMessages(buf[:n])
		if err != nil {
			return err
		}
		found, errno, err := parseNLAck(msgs, seq)
		if err != nil {
			return err
		}
		if found {
			if errno != 0 {
				return fmt.Errorf("netops: reload regdb: %w", unix.Errno(errno))
			}
			return nil
		}
	}
}
