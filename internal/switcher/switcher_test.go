package switcher

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"github.com/bztes/vibes-hopp/internal/evdev"
	"github.com/bztes/vibes-hopp/internal/keymap"
)

type fakeUI struct{ evs []evdev.Event }

func (f *fakeUI) Write(evs ...evdev.Event) error { f.evs = append(f.evs, evs...); return nil }

func (f *fakeUI) has(code uint16, val int32) bool {
	for _, e := range f.evs {
		if e.Type == evdev.EvKey && e.Code == code && e.Value == val {
			return true
		}
	}
	return false
}

type mouse struct {
	b            byte
	dx, dy, w, h int
}

type fakeTarget struct {
	ok   bool
	open bool
	kbd  [][8]byte
	mice []mouse
	fail chan error
}

func (t *fakeTarget) Name() string { return "fake" }
func (t *fakeTarget) EnsureOpen() error {
	if !t.ok {
		return errors.New("down")
	}
	t.open = true
	return nil
}
func (t *fakeTarget) IsOpen() bool       { return t.open }
func (t *fakeTarget) Keyboard(r [8]byte) { t.kbd = append(t.kbd, r) }
func (t *fakeTarget) Mouse(b byte, dx, dy, w, h int) {
	t.mice = append(t.mice, mouse{b, dx, dy, w, h})
}
func (t *fakeTarget) ReleaseAll()          { t.Keyboard([8]byte{}); t.Mouse(0, 0, 0, 0, 0) }
func (t *fakeTarget) Failed() <-chan error { return t.fail }
func (t *fakeTarget) Close()               {}

var (
	kCtrl  = keymap.Codes["KEY_LEFTCTRL"]
	kRCtrl = keymap.Codes["KEY_RIGHTCTRL"]
	kAlt   = keymap.Codes["KEY_LEFTALT"]
	kRAlt  = keymap.Codes["KEY_RIGHTALT"]
	kShift = keymap.Codes["KEY_LEFTSHIFT"]
	kK     = keymap.Codes["KEY_K"]
	kA     = keymap.Codes["KEY_A"]
	bLeft  = keymap.Codes["BTN_LEFT"]
	syn    = evdev.Event{Type: evdev.EvSyn, Code: evdev.SynReport}
)

func setup(t *testing.T) (*Switcher, *grabbed, *fakeUI, *fakeTarget) {
	hk, err := keymap.ParseHotkey("ctrl+alt+k")
	if err != nil {
		t.Fatal(err)
	}
	tgt := &fakeTarget{ok: true, fail: make(chan error)}
	s := New(tgt, hk, []string{"x"}, "")
	ui := &fakeUI{}
	g := &grabbed{path: "/dev/input/event99", name: "fake", ui: ui, held: map[uint16]bool{}}
	s.devices[g.path] = g
	return s, g, ui, tgt
}

func press(s *Switcher, g *grabbed, codes ...uint16) {
	for _, c := range codes {
		s.handle(g, evdev.Event{Type: evdev.EvKey, Code: c, Value: 1})
		s.handle(g, syn)
	}
}

func release(s *Switcher, g *grabbed, codes ...uint16) {
	for _, c := range codes {
		s.handle(g, evdev.Event{Type: evdev.EvKey, Code: c, Value: 0})
		s.handle(g, syn)
	}
}

func TestHotkeyParse(t *testing.T) {
	h, _ := keymap.ParseHotkey("ctrl+alt+k")
	if !h.Matches(map[uint16]bool{kRCtrl: true, kAlt: true, kK: true}, kK) {
		t.Error("right ctrl should satisfy ctrl")
	}
	if h.Matches(map[uint16]bool{kAlt: true, kK: true}, kK) {
		t.Error("missing ctrl")
	}
	if h.Matches(map[uint16]bool{kCtrl: true, kAlt: true, kK: true, kA: true}, kA) {
		t.Error("A is not part of the combo")
	}
	if _, err := keymap.ParseHotkey("ctrl+nosuchkey"); err == nil {
		t.Error("expected error")
	}
	if _, err := keymap.ParseHotkey("scrolllock"); err != nil {
		t.Error(err)
	}
}

func TestKeymap(t *testing.T) {
	for name, want := range map[string]byte{"KEY_A": 0x04, "KEY_Z": 0x1D, "KEY_1": 0x1E, "KEY_0": 0x27,
		"KEY_F12": 0x45, "KEY_F13": 0x68, "KEY_102ND": 0x64, "KEY_KP0": 0x62, "KEY_ENTER": 0x28} {
		if got := keymap.KeyToHID[keymap.Codes[name]]; got != want {
			t.Errorf("%s = %#x, want %#x", name, got, want)
		}
	}
}

func TestLocalPassthrough(t *testing.T) {
	s, g, ui, tgt := setup(t)
	press(s, g, kA)
	if !ui.has(kA, 1) || len(tgt.kbd) != 0 {
		t.Fatal("A should go to the local clone only")
	}
}

func TestSwitchCycle(t *testing.T) {
	s, g, ui, tgt := setup(t)
	press(s, g, kCtrl, kAlt, kK)
	if s.mode != Remote {
		t.Fatal("hotkey did not switch")
	}
	if ui.has(kK, 1) {
		t.Error("hotkey key leaked to local")
	}
	if !ui.has(kCtrl, 0) || !ui.has(kAlt, 0) || len(g.held) != 0 {
		t.Error("modifiers not released locally")
	}
	release(s, g, kK, kAlt, kCtrl)
	if len(tgt.kbd) != 0 {
		t.Error("held hotkey keys leaked to target")
	}
	nUI := len(ui.evs)

	press(s, g, kShift, kA)
	if got := tgt.kbd[len(tgt.kbd)-1]; got != [8]byte{0x02, 0, 0x04} {
		t.Errorf("shift+a report = % x", got)
	}
	release(s, g, kA, kShift)
	if got := tgt.kbd[len(tgt.kbd)-1]; got != [8]byte{} {
		t.Errorf("release report = % x", got)
	}
	if len(ui.evs) != nUI {
		t.Error("remote typing leaked to local")
	}

	for _, ev := range []evdev.Event{
		{Type: evdev.EvRel, Code: evdev.RelX, Value: 5},
		{Type: evdev.EvRel, Code: evdev.RelY, Value: -3},
		{Type: evdev.EvRel, Code: 0x0b, Value: 120}, // REL_WHEEL_HI_RES: ignored
		{Type: evdev.EvRel, Code: evdev.RelWheel, Value: 1},
		syn,
	} {
		s.handle(g, ev)
	}
	if got := tgt.mice[len(tgt.mice)-1]; got != (mouse{0, 5, -3, 1, 0}) {
		t.Errorf("mouse = %+v", got)
	}
	press(s, g, bLeft)
	if got := tgt.mice[len(tgt.mice)-1]; got != (mouse{1, 0, 0, 0, 0}) {
		t.Errorf("button = %+v", got)
	}

	press(s, g, kRCtrl, kRAlt, kK)
	if s.mode != Local {
		t.Fatal("did not switch back")
	}
	if tgt.mice[len(tgt.mice)-1].b != 0 || tgt.kbd[len(tgt.kbd)-1] != [8]byte{} {
		t.Error("target not released on switch back")
	}
	release(s, g, bLeft)
	if ui.has(bLeft, 0) {
		t.Error("button held across switch leaked to local")
	}
}

func TestUnreachableStaysLocal(t *testing.T) {
	s, g, _, tgt := setup(t)
	tgt.ok = false
	press(s, g, kCtrl, kAlt, kK)
	if s.mode != Local {
		t.Fatal("switched to unreachable target")
	}
}

func TestSixKeyRollover(t *testing.T) {
	s, g, _, tgt := setup(t)
	tgt.ok = true
	s.switchTo(Remote)
	var codes []uint16
	var want []byte
	for _, n := range []string{"A", "S", "D", "F", "G", "H", "J"} {
		c := keymap.Codes["KEY_"+n]
		codes = append(codes, c)
		want = append(want, keymap.KeyToHID[c])
	}
	press(s, g, codes...)
	if got := tgt.kbd[len(tgt.kbd)-1]; !bytes.Equal(got[2:], want[:6]) {
		t.Errorf("6KRO report = % x", got)
	}
}

func TestOnMode(t *testing.T) {
	s, _, _, tgt := setup(t)
	var got []string
	s.OnMode = func(m string) { got = append(got, m) }
	tgt.ok = false
	s.switchTo(Remote) // fails: no call
	tgt.ok = true
	s.switchTo(Remote)
	s.shutdown() // must give the monitors back
	if !slices.Equal(got, []string{Remote, Local}) {
		t.Errorf("got %v", got)
	}
}
