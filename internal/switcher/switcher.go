// Package switcher is the heart of the daemon.
//
// Every physical keyboard and mouse is grabbed exclusively (EVIOCGRAB) for
// the daemon's whole lifetime and gets a uinput clone. In local mode events
// pass through the clone unchanged; in remote mode they are translated to
// USB HID reports and handed to the target link. Neither the real devices
// nor the target's virtual HID device are ever disconnected, so switching is
// instant.
package switcher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bztes/vibes-hopp/internal/evdev"
	"github.com/bztes/vibes-hopp/internal/keymap"
)

const (
	Local  = "local"
	Remote = "remote"

	// UinputPrefix names our clones so we never grab them ourselves.
	UinputPrefix = "hopp "
)

// Target is where reports go in remote mode (see sink.Link).
type Target interface {
	Name() string
	EnsureOpen() error
	IsOpen() bool
	Keyboard(r [8]byte)
	Mouse(buttons byte, dx, dy, wheel, hwheel int)
	ReleaseAll()
	Failed() <-chan error
	Close()
}

// Output is the local passthrough clone (see evdev.UInput).
type Output interface {
	Write(evs ...evdev.Event) error
}

// Status is published over D-Bus.
type Status struct {
	Mode      string
	Connected bool
	Devices   []string
}

func IsKeyboard(d *evdev.Device) bool {
	return d.Has(evdev.EvKey, evdev.KeyA) && d.Has(evdev.EvKey, evdev.KeySpace)
}

func IsMouse(d *evdev.Device) bool {
	return d.Has(evdev.EvRel, evdev.RelX) && d.Has(evdev.EvRel, evdev.RelY) && d.Has(evdev.EvKey, evdev.BtnLeft)
}

func Wanted(d *evdev.Device) bool {
	return !strings.HasPrefix(d.Name, UinputPrefix) && (IsKeyboard(d) || IsMouse(d))
}

type grabbed struct {
	path, name string
	dev        *evdev.Device
	ui         Output
	uiClose    func() error
	held       map[uint16]bool // keys currently pressed on the clone
}

type remoteState struct {
	keys                  []byte // HID usages in press order
	mods, buttons         byte
	dx, dy, wheel, hwheel int
	mouseDirty            bool
}

func (r *remoteState) report() [8]byte {
	var rep [8]byte
	rep[0] = r.mods
	copy(rep[2:], r.keys[:min(6, len(r.keys))])
	return rep
}

type devEvents struct {
	path string
	evs  []evdev.Event
	led  bool // events read from the uinput clone
}

type command struct {
	mode  string // "" = toggle
	reply chan error
}

type Switcher struct {
	target   Target
	hotkey   *keymap.Hotkey
	paths    []string // explicit devices; nil = autodetect + hotplug
	onSwitch string
	// OnChange is called (from the switcher goroutine) whenever Status changes.
	OnChange func(Status)
	// OnMode is called (from the switcher goroutine) after control moved to
	// Local or Remote, also when shutting down. It must not block.
	OnMode func(mode string)

	mode       string
	devices    map[string]*grabbed
	down       map[uint16]bool // physically held keys/buttons, all devices
	suppressed map[uint16]bool // held across a switch: ignored until released
	remote     remoteState
	pending    map[string]bool // devices waiting for keys to be released

	events     chan devEvents
	gone       chan string
	cmds       chan command
	reconnect  chan error
	connecting bool
	done       chan struct{}
}

func New(target Target, hotkey *keymap.Hotkey, paths []string, onSwitch string) *Switcher {
	return &Switcher{
		target: target, hotkey: hotkey, paths: paths, onSwitch: onSwitch,
		mode:       Local,
		devices:    map[string]*grabbed{},
		down:       map[uint16]bool{},
		suppressed: map[uint16]bool{},
		pending:    map[string]bool{},
		events:     make(chan devEvents, 256),
		gone:       make(chan string, 16),
		cmds:       make(chan command),
		reconnect:  make(chan error, 1),
		done:       make(chan struct{}),
	}
}

// SetMode / Toggle are safe to call from other goroutines (D-Bus).
func (s *Switcher) SetMode(mode string) error {
	if mode != Local && mode != Remote && mode != "" {
		return fmt.Errorf("invalid mode %q", mode)
	}
	c := command{mode: mode, reply: make(chan error, 1)}
	select {
	case s.cmds <- c:
		return <-c.reply
	case <-s.done:
		return ErrNotRunning
	}
}

func (s *Switcher) Toggle() error { return s.SetMode("") }

func (s *Switcher) status() Status {
	st := Status{Mode: s.mode, Connected: s.target.IsOpen()}
	for _, g := range s.devices {
		st.Devices = append(st.Devices, g.name)
	}
	slices.Sort(st.Devices)
	return st
}

func (s *Switcher) notify() {
	if s.OnChange != nil {
		s.OnChange(s.status())
	}
}

// ---------------------------------------------------------------- devices --

func (s *Switcher) scan() {
	paths := s.paths
	if paths == nil {
		paths = evdev.List()
	}
	for p := range s.pending {
		if _, err := os.Stat(p); err != nil {
			delete(s.pending, p)
		}
	}
	changed := false
	for _, p := range paths {
		if rp, err := filepath.EvalSymlinks(p); err == nil {
			p = rp
		}
		if _, ok := s.devices[p]; ok {
			continue
		}
		d, err := evdev.Open(p)
		if err != nil {
			continue
		}
		if s.paths == nil && !Wanted(d) {
			d.Close()
			continue
		}
		if s.tryGrab(d) {
			changed = true
		}
	}
	if changed {
		s.notify()
	}
}

func (s *Switcher) tryGrab(d *evdev.Device) bool {
	// Grabbing while a key is held (e.g. the Enter that started us) would
	// leave the desktop with a key that never gets released.
	if keys, err := d.ActiveKeys(); err == nil && len(keys) > 0 {
		if !s.pending[d.Path] {
			slog.Info("waiting for keys to be released", "device", d.Name)
		}
		s.pending[d.Path] = true
		d.Close()
		return false
	}
	delete(s.pending, d.Path)
	ui, err := evdev.Clone(d, UinputPrefix+d.Name)
	if err != nil {
		slog.Error("cannot create uinput clone", "device", d.Name, "err", err)
		d.Close()
		return false
	}
	if err := d.Grab(); err != nil {
		slog.Error("cannot grab", "device", d.Name, "path", d.Path, "err", err)
		ui.Close()
		d.Close()
		return false
	}
	g := &grabbed{path: d.Path, name: d.Name, dev: d, ui: ui, uiClose: ui.Close, held: map[uint16]bool{}}
	s.devices[d.Path] = g
	slog.Info("grabbed", "device", d.Name, "path", d.Path)
	go func() {
		for {
			evs, err := d.Read()
			if err != nil {
				select {
				case s.gone <- d.Path:
				case <-s.done:
				}
				return
			}
			select {
			case s.events <- devEvents{path: d.Path, evs: evs}:
			case <-s.done:
				return
			}
		}
	}()
	go func() {
		for {
			evs, err := ui.Read()
			if err != nil {
				return
			}
			select {
			case s.events <- devEvents{path: d.Path, evs: evs, led: true}:
			case <-s.done:
				return
			}
		}
	}()
	return true
}

func (s *Switcher) drop(g *grabbed) {
	slog.Info("released", "device", g.name, "path", g.path)
	delete(s.devices, g.path)
	s.releaseLocal(g)
	if g.dev != nil {
		g.dev.Ungrab()
		g.dev.Close()
	}
	if g.uiClose != nil {
		g.uiClose()
	}
}

func (s *Switcher) releaseLocal(g *grabbed) {
	for code := range g.held {
		g.ui.Write(evdev.Event{Type: evdev.EvKey, Code: code, Value: 0}, evdev.Event{Type: evdev.EvSyn, Code: evdev.SynReport})
	}
	clear(g.held)
}

// ----------------------------------------------------------------- events --

func (s *Switcher) handle(g *grabbed, ev evdev.Event) {
	if ev.Type == evdev.EvKey {
		switch ev.Value {
		case 1:
			s.down[ev.Code] = true
		case 0:
			delete(s.down, ev.Code)
		}
		if s.suppressed[ev.Code] {
			if ev.Value == 0 {
				delete(s.suppressed, ev.Code)
			}
			return
		}
		if ev.Value == 1 && s.hotkey.Matches(s.down, ev.Code) {
			if err := s.switchTo(other(s.mode)); err != nil {
				slog.Warn("cannot switch", "err", err)
			}
			return
		}
	}
	if s.mode == Local {
		s.local(g, ev)
	} else {
		s.toRemote(ev)
	}
}

func other(m string) string {
	if m == Local {
		return Remote
	}
	return Local
}

func (s *Switcher) local(g *grabbed, ev evdev.Event) {
	if ev.Type == evdev.EvKey {
		switch ev.Value {
		case 1:
			g.held[ev.Code] = true
		case 0:
			delete(g.held, ev.Code)
		}
	}
	g.ui.Write(ev)
}

func (s *Switcher) toRemote(ev evdev.Event) {
	r := &s.remote
	switch ev.Type {
	case evdev.EvKey:
		if ev.Value == 2 {
			return // autorepeat is done by the target OS
		}
		pressed := ev.Value == 1
		if bit, ok := keymap.MouseButtonBits[ev.Code]; ok {
			r.buttons = setBit(r.buttons, bit, pressed)
			r.mouseDirty = true
		} else if bit, ok := keymap.ModifierBits[ev.Code]; ok {
			r.mods = setBit(r.mods, bit, pressed)
			s.target.Keyboard(r.report())
		} else if usage, ok := keymap.KeyToHID[ev.Code]; ok {
			i := slices.Index(r.keys, usage)
			switch {
			case pressed && i < 0:
				r.keys = append(r.keys, usage)
			case !pressed && i >= 0:
				r.keys = slices.Delete(r.keys, i, i+1)
			default:
				return
			}
			s.target.Keyboard(r.report())
		}
	case evdev.EvRel:
		switch ev.Code {
		case evdev.RelX:
			r.dx += int(ev.Value)
		case evdev.RelY:
			r.dy += int(ev.Value)
		case evdev.RelWheel:
			r.wheel += int(ev.Value)
		case evdev.RelHWheel:
			r.hwheel += int(ev.Value)
		default:
			return // *_HI_RES duplicates etc.
		}
		r.mouseDirty = true
	case evdev.EvSyn:
		if ev.Code == evdev.SynReport && r.mouseDirty {
			s.target.Mouse(r.buttons, r.dx, r.dy, r.wheel, r.hwheel)
			r.dx, r.dy, r.wheel, r.hwheel = 0, 0, 0, 0
			r.mouseDirty = false
		}
	}
}

func setBit(v, bit byte, on bool) byte {
	if on {
		return v | bit
	}
	return v &^ bit
}

// -------------------------------------------------------------- switching --

func (s *Switcher) setMode(to string) {
	if to == s.mode {
		return
	}
	s.mode = to
	if s.OnMode != nil {
		s.OnMode(to)
	}
}

func (s *Switcher) switchTo(to string) error {
	if to == s.mode {
		return nil
	}
	if to == Remote {
		if err := s.target.EnsureOpen(); err != nil {
			s.notify()
			return fmt.Errorf("target not reachable: %w", err)
		}
	}
	// Release everything on the side we're leaving.
	if s.mode == Local {
		for _, g := range s.devices {
			s.releaseLocal(g)
		}
	} else {
		s.target.ReleaseAll()
		s.remote = remoteState{}
	}
	// Keys still physically held (e.g. the hotkey's modifiers) must not
	// leak to the new side; they are ignored until released.
	s.suppressed = maps.Clone(s.down)
	s.setMode(to)
	slog.Info("control switched", "to", to)
	if s.onSwitch != "" {
		cmd := exec.Command("/bin/sh", "-c", s.onSwitch)
		cmd.Env = append(os.Environ(), "HOPP_MODE="+to)
		if err := cmd.Start(); err != nil {
			slog.Warn("on-switch command failed", "err", err)
		} else {
			go cmd.Wait()
		}
	}
	s.notify()
	return nil
}

func (s *Switcher) tryReconnect() {
	if s.connecting || s.target.IsOpen() {
		return
	}
	s.connecting = true
	go func() { s.reconnect <- s.target.EnsureOpen() }()
}

// ------------------------------------------------------------------- loop --

// Run blocks until ctx is cancelled.
func (s *Switcher) Run(ctx context.Context) error {
	s.scan()
	if len(s.devices) == 0 && len(s.pending) == 0 {
		slog.Warn("no keyboards or mice found (running as root?)")
	}
	slog.Info("ready", "hotkey", s.hotkey.String(), "backend", s.target.Name())
	s.tryReconnect()
	s.notify()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	defer s.shutdown()
	n := 0
	for {
		select {
		case <-ctx.Done():
			return nil
		case de := <-s.events:
			g, ok := s.devices[de.path]
			if !ok {
				continue
			}
			for _, ev := range de.evs {
				if de.led {
					if ev.Type == evdev.EvLed && g.dev != nil {
						g.dev.SetLED(ev.Code, ev.Value != 0)
					}
					continue
				}
				s.handle(g, ev)
			}
		case p := <-s.gone:
			if g, ok := s.devices[p]; ok {
				s.drop(g)
				s.notify()
			}
		case c := <-s.cmds:
			to := c.mode
			if to == "" {
				to = other(s.mode)
			}
			c.reply <- s.switchTo(to)
		case err := <-s.target.Failed():
			if s.mode == Remote {
				slog.Warn("link to target lost, returning control to this PC", "err", err)
				s.switchTo(Local)
			}
			s.notify()
		case err := <-s.reconnect:
			s.connecting = false
			if err == nil {
				s.notify()
			}
		case <-tick.C:
			n++
			if len(s.pending) > 0 || n%8 == 0 {
				s.scan()
			}
			if n%8 == 0 {
				s.tryReconnect()
			}
		}
	}
}

func (s *Switcher) shutdown() {
	close(s.done)
	if s.mode == Remote {
		s.target.ReleaseAll()
	}
	for _, g := range s.devices {
		s.drop(g)
	}
	s.target.Close()
	// This PC has its input back; don't leave a stale "remote" published.
	s.setMode(Local)
	s.notify()
}

// ErrNotRunning is returned when the daemon is shutting down.
var ErrNotRunning = errors.New("switcher not running")
