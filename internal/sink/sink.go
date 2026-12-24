// Package sink delivers USB HID reports to the target PC.
//
// Writes run on a worker goroutine so a slow or stalled link (9600 baud
// serial, a sleeping target) never blocks local input handling. Relative
// mouse motion is merged while the link is busy, so the pointer stays
// responsive instead of lagging behind a growing queue.
package sink

import (
	"encoding/binary"
	"fmt"
	"log/slog"
	"sync"
)

// Driver talks to one kind of hardware.
type Driver interface {
	Name() string
	Open() error
	Close() error
	WriteKbd(report [8]byte) error
	WriteMouse(buttons byte, dx, dy, wheel, hwheel int) error
	MouseLimit() int // max |dx|,|dy| per report
}

type item struct {
	kbd                   bool
	report                [8]byte
	buttons               byte
	dx, dy, wheel, hwheel int
}

// Link queues reports and writes them through a Driver.
type Link struct {
	drv    Driver
	mu     sync.Mutex
	cond   *sync.Cond
	q      []*item
	open   bool
	closed bool
	failed chan error
	done   chan struct{}
}

func New(drv Driver) *Link {
	l := &Link{drv: drv, failed: make(chan error, 1), done: make(chan struct{})}
	l.cond = sync.NewCond(&l.mu)
	go l.worker()
	return l
}

func (l *Link) Name() string { return l.drv.Name() }

// Failed delivers an error whenever an open link breaks.
func (l *Link) Failed() <-chan error { return l.failed }

func (l *Link) IsOpen() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.open
}

// EnsureOpen (re)opens the link if it is not open.
func (l *Link) EnsureOpen() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open {
		return nil
	}
	if err := l.drv.Open(); err != nil {
		return fmt.Errorf("%s: %w", l.drv.Name(), err)
	}
	l.open = true
	slog.Info("target link up", "backend", l.drv.Name())
	return nil
}

func (l *Link) Keyboard(r [8]byte) {
	l.mu.Lock()
	if !l.open { // link down: drop instead of sending stale input later
		l.mu.Unlock()
		return
	}
	l.q = append(l.q, &item{kbd: true, report: r})
	l.mu.Unlock()
	l.cond.Signal()
}

func (l *Link) Mouse(buttons byte, dx, dy, wheel, hwheel int) {
	l.mu.Lock()
	if !l.open {
		l.mu.Unlock()
		return
	}
	if n := len(l.q); n > 0 && !l.q[n-1].kbd && l.q[n-1].buttons == buttons {
		last := l.q[n-1] // link is busy: merge into the waiting report
		last.dx += dx
		last.dy += dy
		last.wheel += wheel
		last.hwheel += hwheel
	} else {
		l.q = append(l.q, &item{buttons: buttons, dx: dx, dy: dy, wheel: wheel, hwheel: hwheel})
	}
	l.mu.Unlock()
	l.cond.Signal()
}

func (l *Link) ReleaseAll() {
	l.Keyboard([8]byte{})
	l.Mouse(0, 0, 0, 0, 0)
}

// Close drains the queue (briefly) and closes the driver.
func (l *Link) Close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.cond.Broadcast()
	<-l.done
	l.mu.Lock()
	if l.open {
		_ = l.drv.Close()
		l.open = false
	}
	l.mu.Unlock()
}

func (l *Link) worker() {
	defer close(l.done)
	for {
		l.mu.Lock()
		for len(l.q) == 0 && !l.closed {
			l.cond.Wait()
		}
		if len(l.q) == 0 { // closed and drained
			l.mu.Unlock()
			return
		}
		it := l.q[0]
		l.q = l.q[1:]
		open := l.open
		l.mu.Unlock()
		if !open {
			continue // link down: drop
		}
		var err error
		if it.kbd {
			err = l.drv.WriteKbd(it.report)
		} else {
			err = l.sendMouse(it)
		}
		if err != nil {
			slog.Error("target link failed", "backend", l.drv.Name(), "err", err)
			l.mu.Lock()
			l.q = nil
			_ = l.drv.Close()
			l.open = false
			l.mu.Unlock()
			select {
			case l.failed <- err:
			default:
			}
		}
	}
}

// Chunks splits a relative delta into steps within ±limit.
func Chunks(total, limit int) []int {
	var out []int
	for {
		step := max(-limit, min(limit, total))
		out = append(out, step)
		total -= step
		if total == 0 {
			return out
		}
	}
}

func clamp8(v int) int { return max(-127, min(127, v)) }

func (l *Link) sendMouse(it *item) error {
	lim := l.drv.MouseLimit()
	xs, ys := Chunks(it.dx, lim), Chunks(it.dy, lim)
	n := max(len(xs), len(ys))
	for i := 0; i < n; i++ {
		var x, y, w, h int
		if i < len(xs) {
			x = xs[i]
		}
		if i < len(ys) {
			y = ys[i]
		}
		if i == 0 {
			w, h = clamp8(it.wheel), clamp8(it.hwheel)
		}
		if err := l.drv.WriteMouse(it.buttons, x, y, w, h); err != nil {
			return err
		}
	}
	return nil
}

// GadgetMouseReport encodes the 7-byte report matching the mouse descriptor
// in setup-gadget.sh: buttons, int16 x, int16 y, int8 wheel, int8 pan.
func GadgetMouseReport(buttons byte, dx, dy, wheel, hwheel int) []byte {
	b := make([]byte, 7)
	b[0] = buttons & 0x1F
	binary.LittleEndian.PutUint16(b[1:], uint16(int16(dx)))
	binary.LittleEndian.PutUint16(b[3:], uint16(int16(dy)))
	b[5] = byte(int8(wheel))
	b[6] = byte(int8(hwheel))
	return b
}
