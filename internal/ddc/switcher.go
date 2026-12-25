package ddc

import (
	"log/slog"
	"time"
)

// Switcher moves monitors to the other PC's input and back. DDC/CI is slow,
// so the work happens on a goroutine and never delays keyboard or mouse.
type Switcher struct {
	rules Rules
	want  chan bool // newest requested state; true = other PC
	done  chan struct{}

	// previous is the input each monitor had before it was switched. Entries
	// are kept, because a monitor may ignore the request to switch back.
	previous map[Monitor]byte
	switched []Monitor

	// replaced in tests
	list  func() []Monitor
	get   func(Monitor) (byte, error)
	set   func(Monitor, byte) error
	pause time.Duration // between attempts
}

func NewSwitcher(rules Rules) *Switcher {
	s := newSwitcher(rules)
	go s.run()
	return s
}

func newSwitcher(rules Rules) *Switcher {
	return &Switcher{
		rules: rules, want: make(chan bool, 1), done: make(chan struct{}),
		previous: map[Monitor]byte{},
		list:     Monitors, get: Monitor.Input, set: Monitor.SetInput,
		pause: 500 * time.Millisecond,
	}
}

// Switch requests a state and returns at once; only the newest one counts.
// It must not be called concurrently with itself or Close.
func (s *Switcher) Switch(remote bool) {
	select {
	case <-s.want:
	default:
	}
	s.want <- remote
}

// Close waits for the last requested state to be applied.
func (s *Switcher) Close() {
	close(s.want)
	<-s.done
}

func (s *Switcher) run() {
	defer close(s.done)
	for remote := range s.want {
		if remote {
			s.toRemote()
		} else {
			s.toLocal()
		}
	}
}

func (s *Switcher) toRemote() {
	found := false
	for _, m := range s.list() {
		to, ok := s.rules.input(m.Connector)
		if !ok {
			continue
		}
		found = true
		var cur byte
		err := s.retry(func() (err error) { cur, err = s.get(m); return })
		if err != nil {
			// Without knowing the way back, better leave it alone.
			slog.Warn("cannot read monitor input, not switching it", "monitor", m.Connector, "err", err)
			continue
		}
		if cur != to {
			s.previous[m] = cur
			if err := s.retry(func() error { return s.set(m, to) }); err != nil {
				slog.Warn("cannot switch monitor input", "monitor", m.Connector, "err", err)
			} else {
				slog.Info("monitor input switched", "monitor", m.Connector, "to", InputName(to))
			}
		}
		if _, ok := s.previous[m]; ok {
			s.switched = append(s.switched, m)
		}
	}
	if !found {
		slog.Warn("monitor-input: no matching monitor found (see `hopp monitors`)")
	}
}

func (s *Switcher) toLocal() {
	for _, m := range s.switched {
		to := s.previous[m]
		if err := s.retry(func() error { return s.set(m, to) }); err != nil {
			slog.Warn("cannot switch monitor input back", "monitor", m.Connector, "err", err)
		} else {
			slog.Info("monitor input switched", "monitor", m.Connector, "to", InputName(to))
		}
	}
	s.switched = nil
}

// retry: DDC/CI is unreliable, more so while a monitor wakes up or switches.
func (s *Switcher) retry(f func() error) (err error) {
	for i := range 4 {
		if i > 0 {
			time.Sleep(s.pause)
		}
		if err = f(); err == nil {
			return nil
		}
	}
	return err
}
