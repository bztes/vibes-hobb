package sink

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestChunks(t *testing.T) {
	for _, c := range []struct {
		total, lim int
		want       []int
	}{{300, 127, []int{127, 127, 46}}, {-5, 127, []int{-5}}, {0, 127, []int{0}}, {-254, 127, []int{-127, -127}}} {
		if got := Chunks(c.total, c.lim); !slices.Equal(got, c.want) {
			t.Errorf("Chunks(%d) = %v, want %v", c.total, got, c.want)
		}
	}
}

func TestReports(t *testing.T) {
	if got := GadgetMouseReport(1, -1, 300, -1, 0); !bytes.Equal(got, []byte{1, 0xff, 0xff, 0x2c, 0x01, 0xff, 0}) {
		t.Errorf("mouse report % x", got)
	}
	f := CH9329Frame(0x02, make([]byte, 8))
	if !bytes.Equal(f[:5], []byte{0x57, 0xAB, 0, 0x02, 8}) || f[len(f)-1] != byte((0x57+0xAB+0x02+0x08)&0xFF) {
		t.Errorf("frame % x", f)
	}
}

// slowDriver blocks until released, to let the Link queue up motion.
type slowDriver struct {
	mu    sync.Mutex
	gate  chan struct{}
	kbd   int
	moves []int
}

func (d *slowDriver) Name() string    { return "slow" }
func (d *slowDriver) Open() error     { return nil }
func (d *slowDriver) Close() error    { return nil }
func (d *slowDriver) MouseLimit() int { return 127 }
func (d *slowDriver) WriteKbd([8]byte) error {
	d.mu.Lock()
	d.kbd++
	d.mu.Unlock()
	return nil
}
func (d *slowDriver) WriteMouse(b byte, dx, dy, w, h int) error {
	<-d.gate
	d.mu.Lock()
	d.moves = append(d.moves, dx)
	d.mu.Unlock()
	return nil
}

func TestLinkCoalescesMotion(t *testing.T) {
	d := &slowDriver{gate: make(chan struct{}, 100)}
	l := New(d)
	l.EnsureOpen()
	l.Mouse(0, 10, 0, 0, 0) // picked up by the worker, blocks on gate
	time.Sleep(20 * time.Millisecond)
	for i := 0; i < 50; i++ {
		l.Mouse(0, 10, 0, 0, 0) // merged into one queued report
	}
	for i := 0; i < 100; i++ {
		d.gate <- struct{}{}
	}
	l.Close()
	total := 0
	for _, m := range d.moves {
		total += m
		if m > 127 {
			t.Errorf("chunk too large: %d", m)
		}
	}
	if total != 510 {
		t.Errorf("total motion %d, want 510", total)
	}
	if len(d.moves) > 6 {
		t.Errorf("expected coalescing, got %d writes", len(d.moves))
	}
}

func TestNetRelayRoundTrip(t *testing.T) {
	// Covered in relay_test.go (avoids an import cycle); here just check
	// that a closed link drops reports instead of blocking.
	dir := t.TempDir()
	g := &Gadget{KbdPath: filepath.Join(dir, "k"), MousePath: filepath.Join(dir, "m")}
	os.WriteFile(g.KbdPath, nil, 0o600)
	os.WriteFile(g.MousePath, nil, 0o600)
	l := New(g)
	l.Keyboard([8]byte{1}) // not open: dropped
	if err := l.EnsureOpen(); err != nil {
		t.Fatal(err)
	}
	l.Keyboard([8]byte{2})
	l.Mouse(0, 40000, 0, 0, 0)
	l.Close()
	k, _ := os.ReadFile(g.KbdPath)
	m, _ := os.ReadFile(g.MousePath)
	if !bytes.Equal(k, []byte{2, 0, 0, 0, 0, 0, 0, 0}) {
		t.Errorf("kbd % x", k)
	}
	if len(m) != 14 { // 40000 = 32767 + 7233
		t.Errorf("mouse % x", m)
	}
}
