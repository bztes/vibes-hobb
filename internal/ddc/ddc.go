// Package ddc switches the input source of external monitors over DDC/CI,
// the control channel in every HDMI/DisplayPort/DVI cable. Linux exposes it
// as /dev/i2c-N (kernel module i2c-dev).
package ddc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	ioctlSlave      = 0x0703 // I2C_SLAVE
	ioctlSlaveForce = 0x0706 // I2C_SLAVE_FORCE

	ddcAddr   = 0x37 // 7-bit I2C address of the monitor's DDC/CI endpoint
	hostAddr  = 0x51 // source address in host messages
	hostSeed  = 0x6E // checksum seeds: the 8-bit destination address
	replySeed = 0x50

	vcpInput = 0x60 // "input source" control

	settle = 50 * time.Millisecond // minimum pause after a message (DDC/CI spec)
)

// Input source values from the MCCS standard.
var inputs = []struct {
	name  string
	value byte
}{
	{"vga1", 0x01}, {"vga2", 0x02}, {"dvi1", 0x03}, {"dvi2", 0x04},
	{"dp1", 0x0F}, {"dp2", 0x10}, {"hdmi1", 0x11}, {"hdmi2", 0x12},
	{"usbc", 0x1B},
}

// InputName returns the name of an input value, or its number.
func InputName(v byte) string {
	for _, in := range inputs {
		if in.value == v {
			return in.name
		}
	}
	return fmt.Sprintf("0x%02x", v)
}

func parseInput(s string) (byte, error) {
	for _, in := range inputs {
		if strings.EqualFold(in.name, s) {
			return in.value, nil
		}
	}
	n, err := strconv.ParseUint(s, 0, 8)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("unknown monitor input %q (use e.g. hdmi1, dp1, usbc or a number)", s)
	}
	return byte(n), nil
}

// Rule selects an input for one connector, or for all if Connector is "".
type Rule struct {
	Connector string
	Input     byte
}

type Rules []Rule

// ParseRules parses a comma-separated list of `input` or `connector:input`,
// e.g. "hdmi1" or "DP-1:hdmi1, HDMI-A-1:dp2".
func ParseRules(s string) (Rules, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	var rs Rules
	for part := range strings.SplitSeq(s, ",") {
		conn, in, ok := strings.Cut(part, ":")
		if !ok {
			conn, in = "", part
		} else if conn = strings.TrimSpace(conn); conn == "" {
			return nil, fmt.Errorf("missing connector name in %q", part)
		}
		v, err := parseInput(strings.TrimSpace(in))
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(rs, func(r Rule) bool { return strings.EqualFold(r.Connector, conn) }) {
			return nil, fmt.Errorf("more than one input for the same monitor in %q", s)
		}
		rs = append(rs, Rule{conn, v})
	}
	return rs, nil
}

// input returns the input for a connector; naming it beats the general rule.
func (rs Rules) input(connector string) (v byte, ok bool) {
	for _, r := range rs {
		if strings.EqualFold(r.Connector, connector) {
			return r.Input, true
		}
		if r.Connector == "" {
			v, ok = r.Input, true
		}
	}
	return v, ok
}

// Monitor is a connected external monitor.
type Monitor struct {
	Connector string // DRM name, e.g. DP-1
	Bus       string // e.g. /dev/i2c-5
}

// Monitors lists the connected external monitors that have a DDC bus.
func Monitors() []Monitor { return monitors("/sys/class/drm") }

func monitors(root string) []Monitor {
	var ms []Monitor
	dirs, _ := filepath.Glob(filepath.Join(root, "card*-*"))
	for _, dir := range dirs {
		_, conn, _ := strings.Cut(filepath.Base(dir), "-")
		if strings.HasPrefix(conn, "eDP") || strings.HasPrefix(conn, "LVDS") || strings.HasPrefix(conn, "DSI") {
			continue // built-in panels have no inputs to switch
		}
		if st, err := os.ReadFile(filepath.Join(dir, "status")); err != nil || strings.TrimSpace(string(st)) != "connected" {
			continue
		}
		if bus := busOf(dir); bus != "" {
			ms = append(ms, Monitor{conn, "/dev/" + bus})
		}
	}
	return ms
}

// busOf finds a connector's I2C adapter. DisplayPort has its own as a child;
// that one is preferred over `ddc`, which others link to.
func busOf(dir string) string {
	if c, _ := filepath.Glob(filepath.Join(dir, "i2c-*")); len(c) > 0 {
		return filepath.Base(c[0])
	}
	if p, err := filepath.EvalSymlinks(filepath.Join(dir, "ddc")); err == nil {
		if b := filepath.Base(p); strings.HasPrefix(b, "i2c-") {
			return b
		}
	}
	return ""
}

func (m Monitor) open() (*os.File, error) {
	f, err := os.OpenFile(m.Bus, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w (is the i2c-dev kernel module loaded?)", err)
	} else if err != nil {
		return nil, err
	}
	errno := ioctl(f, ioctlSlave)
	if errno == syscall.EBUSY { // a kernel driver such as ddcci uses it too
		errno = ioctl(f, ioctlSlaveForce)
	}
	if errno != 0 {
		f.Close()
		return nil, fmt.Errorf("%s: %w", m.Bus, errno)
	}
	return f, nil
}

func ioctl(f *os.File, req uintptr) syscall.Errno {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), req, ddcAddr)
	return errno
}

// Input reads the monitor's current input.
func (m Monitor) Input() (byte, error) {
	f, err := m.open()
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if _, err := f.Write(message(0x01, vcpInput)); err != nil {
		return 0, err
	}
	time.Sleep(settle)
	buf := make([]byte, 11)
	if _, err := f.Read(buf); err != nil {
		return 0, err
	}
	time.Sleep(settle)
	return parseReply(buf)
}

// SetInput switches the monitor to an input.
func (m Monitor) SetInput(v byte) error {
	f, err := m.open()
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(message(0x03, vcpInput, 0, v)); err != nil {
		return err
	}
	time.Sleep(settle)
	return nil
}

func message(payload ...byte) []byte {
	b := append([]byte{hostAddr, 0x80 | byte(len(payload))}, payload...)
	return append(b, checksum(hostSeed, b))
}

func checksum(seed byte, b []byte) byte {
	for _, x := range b {
		seed ^= x
	}
	return seed
}

// parseReply decodes a "VCP feature reply":
// source, length, 0x02, result, code, type, max (2 bytes), current (2), checksum
func parseReply(b []byte) (byte, error) {
	if len(b) != 11 || b[1] != 0x88 || b[2] != 0x02 || b[4] != vcpInput || checksum(replySeed, b[:10]) != b[10] {
		return 0, fmt.Errorf("invalid DDC/CI reply % x", b)
	}
	if b[3] != 0 {
		return 0, errors.New("monitor does not support input switching")
	}
	if b[9] == 0 {
		return 0, errors.New("monitor does not report its input")
	}
	return b[9], nil // the high byte is junk on some monitors
}
