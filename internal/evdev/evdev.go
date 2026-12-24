// Package evdev is a minimal, dependency-free wrapper around the Linux evdev
// and uinput interfaces: enough to grab a device, read its events, set LEDs,
// and create a virtual clone of it.
package evdev

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Event types and codes used here.
const (
	EvSyn = 0x00
	EvKey = 0x01
	EvRel = 0x02
	EvAbs = 0x03
	EvMsc = 0x04
	EvLed = 0x11

	SynReport  = 0
	SynDropped = 3

	RelX      = 0x00
	RelY      = 0x01
	RelHWheel = 0x06
	RelWheel  = 0x08

	KeyA     = 30
	KeySpace = 57
	BtnLeft  = 0x110
)

const eventSize = 24 // struct input_event on 64-bit: timeval(16) + u16 + u16 + s32

type Event struct {
	Type  uint16
	Code  uint16
	Value int32
}

func ioc(dir, typ, nr, size uintptr) uintptr { return dir<<30 | size<<16 | typ<<8 | nr }

const (
	iocWrite = 1
	iocRead  = 2
)

func eviocgname(n uintptr) uintptr    { return ioc(iocRead, 'E', 0x06, n) }
func eviocgprop(n uintptr) uintptr    { return ioc(iocRead, 'E', 0x09, n) }
func eviocgkey(n uintptr) uintptr     { return ioc(iocRead, 'E', 0x18, n) }
func eviocgbit(ev, n uintptr) uintptr { return ioc(iocRead, 'E', 0x20+ev, n) }
func eviocgabs(abs uintptr) uintptr   { return ioc(iocRead, 'E', 0x40+abs, 24) }

var (
	eviocgid     = ioc(iocRead, 'E', 0x02, 8)
	eviocgrab    = ioc(iocWrite, 'E', 0x90, 4)
	uiDevCreate  = ioc(0, 'U', 1, 0)
	uiDevDestroy = ioc(0, 'U', 2, 0)
	uiDevSetup   = ioc(iocWrite, 'U', 3, 92)
	uiAbsSetup   = ioc(iocWrite, 'U', 4, 28)
	uiSetEvBit   = ioc(iocWrite, 'U', 100, 4)
	uiSetPropBit = ioc(iocWrite, 'U', 110, 4)
)

// uiSetBit returns UI_SET_<type>BIT for an event type, or 0 if unsupported.
func uiSetBit(evType uint16) uintptr {
	switch evType {
	case EvKey:
		return ioc(iocWrite, 'U', 101, 4)
	case EvRel:
		return ioc(iocWrite, 'U', 102, 4)
	case EvAbs:
		return ioc(iocWrite, 'U', 103, 4)
	case EvMsc:
		return ioc(iocWrite, 'U', 104, 4)
	case EvLed:
		return ioc(iocWrite, 'U', 105, 4)
	}
	return 0
}

func ioctl(f *os.File, req, arg uintptr) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno unix.Errno
	if err := rc.Control(func(fd uintptr) {
		_, _, errno = unix.Syscall(unix.SYS_IOCTL, fd, req, arg)
	}); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

func ioctlBuf(f *os.File, req uintptr, buf []byte) error {
	return ioctl(f, req, uintptr(unsafe.Pointer(&buf[0])))
}

func bits(buf []byte) []uint16 {
	var out []uint16
	for i, b := range buf {
		for j := 0; j < 8; j++ {
			if b&(1<<j) != 0 {
				out = append(out, uint16(i*8+j))
			}
		}
	}
	return out
}

func encode(ev Event) []byte {
	b := make([]byte, eventSize)
	binary.LittleEndian.PutUint16(b[16:], ev.Type)
	binary.LittleEndian.PutUint16(b[18:], ev.Code)
	binary.LittleEndian.PutUint32(b[20:], uint32(ev.Value))
	return b
}

func decode(buf []byte) []Event {
	evs := make([]Event, 0, len(buf)/eventSize)
	for off := 0; off+eventSize <= len(buf); off += eventSize {
		evs = append(evs, Event{
			Type:  binary.LittleEndian.Uint16(buf[off+16:]),
			Code:  binary.LittleEndian.Uint16(buf[off+18:]),
			Value: int32(binary.LittleEndian.Uint32(buf[off+20:])),
		})
	}
	return evs
}

// InputID mirrors struct input_id.
type InputID struct{ Bustype, Vendor, Product, Version uint16 }

// AbsInfo mirrors struct input_absinfo.
type AbsInfo struct{ Value, Minimum, Maximum, Fuzz, Flat, Resolution int32 }

// Device is an open /dev/input/eventN node.
type Device struct {
	Path  string
	Name  string
	ID    InputID
	Caps  map[uint16][]uint16 // event type -> supported codes
	Props []uint16
	Abs   map[uint16]AbsInfo
	f     *os.File
}

// Open opens and queries an evdev node.
func Open(path string) (*Device, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		if f, err = os.OpenFile(path, os.O_RDONLY, 0); err != nil {
			return nil, err
		}
	}
	d := &Device{Path: path, f: f, Caps: map[uint16][]uint16{}, Abs: map[uint16]AbsInfo{}}
	name := make([]byte, 256)
	if err := ioctlBuf(f, eviocgname(uintptr(len(name))), name); err == nil {
		d.Name = string(bytes.TrimRight(name, "\x00"))
	}
	id := make([]byte, 8)
	if err := ioctlBuf(f, eviocgid, id); err == nil {
		d.ID = InputID{
			binary.LittleEndian.Uint16(id[0:]), binary.LittleEndian.Uint16(id[2:]),
			binary.LittleEndian.Uint16(id[4:]), binary.LittleEndian.Uint16(id[6:]),
		}
	}
	evbits := make([]byte, 4)
	if err := ioctlBuf(f, eviocgbit(0, uintptr(len(evbits))), evbits); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: not an evdev device: %w", path, err)
	}
	for _, t := range bits(evbits) {
		if t == EvSyn {
			continue
		}
		buf := make([]byte, 96) // KEY_MAX/8 + 1
		if err := ioctlBuf(f, eviocgbit(uintptr(t), uintptr(len(buf))), buf); err == nil {
			d.Caps[t] = bits(buf)
		}
	}
	props := make([]byte, 4)
	if err := ioctlBuf(f, eviocgprop(uintptr(len(props))), props); err == nil {
		d.Props = bits(props)
	}
	for _, code := range d.Caps[EvAbs] {
		buf := make([]byte, 24)
		if err := ioctlBuf(f, eviocgabs(uintptr(code)), buf); err == nil {
			var ai AbsInfo
			_ = binary.Read(bytes.NewReader(buf), binary.LittleEndian, &ai)
			d.Abs[code] = ai
		}
	}
	return d, nil
}

func (d *Device) Has(evType, code uint16) bool {
	for _, c := range d.Caps[evType] {
		if c == code {
			return true
		}
	}
	return false
}

// ActiveKeys returns the keys currently held down on the device.
func (d *Device) ActiveKeys() ([]uint16, error) {
	buf := make([]byte, 96)
	if err := ioctlBuf(d.f, eviocgkey(uintptr(len(buf))), buf); err != nil {
		return nil, err
	}
	return bits(buf), nil
}

func (d *Device) Grab() error   { return ioctl(d.f, eviocgrab, 1) }
func (d *Device) Ungrab() error { return ioctl(d.f, eviocgrab, 0) }

// Read blocks until events are available (or the device is closed/removed).
func (d *Device) Read() ([]Event, error) {
	buf := make([]byte, eventSize*64)
	n, err := d.f.Read(buf)
	if err != nil {
		return nil, err
	}
	return decode(buf[:n]), nil
}

func (d *Device) SetLED(code uint16, on bool) error {
	v := int32(0)
	if on {
		v = 1
	}
	_, err := d.f.Write(append(encode(Event{EvLed, code, v}), encode(Event{EvSyn, SynReport, 0})...))
	return err
}

func (d *Device) Close() error { return d.f.Close() }

// IsGone reports whether err means the device was unplugged.
func IsGone(err error) bool {
	return errors.Is(err, unix.ENODEV) || errors.Is(err, os.ErrClosed)
}

// List returns /dev/input/event* sorted numerically.
func List() []string {
	paths, _ := filepath.Glob("/dev/input/event*")
	num := func(p string) int {
		n, _ := strconv.Atoi(strings.TrimPrefix(filepath.Base(p), "event"))
		return n
	}
	sort.Slice(paths, func(i, j int) bool { return num(paths[i]) < num(paths[j]) })
	return paths
}

// ------------------------------------------------------------------ uinput --

// UInput is a virtual input device.
type UInput struct {
	f *os.File
}

// Clone creates a uinput device with the same capabilities as d.
func Clone(d *Device, name string) (*UInput, error) {
	f, err := os.OpenFile("/dev/uinput", os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	u := &UInput{f: f}
	fail := func(err error) (*UInput, error) { f.Close(); return nil, err }

	for t, codes := range d.Caps {
		set := uiSetBit(t)
		if set == 0 {
			continue
		}
		if err := ioctl(f, uiSetEvBit, uintptr(t)); err != nil {
			return fail(fmt.Errorf("UI_SET_EVBIT %d: %w", t, err))
		}
		for _, c := range codes {
			if err := ioctl(f, set, uintptr(c)); err != nil {
				return fail(fmt.Errorf("UI_SET bit %d/%d: %w", t, c, err))
			}
		}
	}
	for _, p := range d.Props {
		_ = ioctl(f, uiSetPropBit, uintptr(p))
	}
	for code, ai := range d.Abs {
		buf := make([]byte, 28)
		binary.LittleEndian.PutUint16(buf, code)
		for i, v := range []int32{ai.Value, ai.Minimum, ai.Maximum, ai.Fuzz, ai.Flat, ai.Resolution} {
			binary.LittleEndian.PutUint32(buf[4+4*i:], uint32(v))
		}
		if err := ioctlBuf(f, uiAbsSetup, buf); err != nil {
			return fail(fmt.Errorf("UI_ABS_SETUP: %w", err))
		}
	}
	setup := make([]byte, 92)
	binary.LittleEndian.PutUint16(setup[0:], d.ID.Bustype)
	binary.LittleEndian.PutUint16(setup[2:], d.ID.Vendor)
	binary.LittleEndian.PutUint16(setup[4:], d.ID.Product)
	binary.LittleEndian.PutUint16(setup[6:], d.ID.Version)
	if len(name) > 79 {
		name = name[:79]
	}
	copy(setup[8:], name)
	if err := ioctlBuf(f, uiDevSetup, setup); err != nil {
		return fail(fmt.Errorf("UI_DEV_SETUP: %w", err))
	}
	if err := ioctl(f, uiDevCreate, 0); err != nil {
		return fail(fmt.Errorf("UI_DEV_CREATE: %w", err))
	}
	return u, nil
}

func (u *UInput) Write(evs ...Event) error {
	buf := make([]byte, 0, eventSize*len(evs))
	for _, ev := range evs {
		buf = append(buf, encode(ev)...)
	}
	_, err := u.f.Write(buf)
	return err
}

// Read returns events the kernel sends to the virtual device (e.g. EV_LED
// when the desktop toggles Caps Lock).
func (u *UInput) Read() ([]Event, error) {
	buf := make([]byte, eventSize*16)
	n, err := u.f.Read(buf)
	if err != nil {
		return nil, err
	}
	return decode(buf[:n]), nil
}

func (u *UInput) Close() error {
	_ = ioctl(u.f, uiDevDestroy, 0)
	return u.f.Close()
}
