package evdev

import (
	"os"
	"slices"
	"testing"
	"time"
)

// Integration test against the real kernel. It only touches virtual devices
// it creates itself. Run with: sudo go test ./internal/evdev
func TestUinputRoundTrip(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root (uinput + evdev access)")
	}
	const ledCapsl = 1
	src := &Device{
		Name: "hopp-selftest source",
		ID:   InputID{Bustype: 0x03, Vendor: 0x1234, Product: 0x5678, Version: 1},
		Caps: map[uint16][]uint16{
			EvKey: {KeyA, KeySpace, BtnLeft},
			EvRel: {RelX, RelY, RelWheel},
			EvLed: {ledCapsl},
		},
	}
	ui, err := Clone(src, src.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer ui.Close()

	var dev *Device
	for deadline := time.Now().Add(3 * time.Second); dev == nil && time.Now().Before(deadline); {
		for _, p := range List() {
			if d, err := Open(p); err == nil {
				if d.Name == src.Name {
					dev = d
					break
				}
				d.Close()
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if dev == nil {
		t.Fatal("virtual device did not appear in /dev/input")
	}
	defer dev.Close()
	if dev.ID != src.ID {
		t.Errorf("id = %+v, want %+v", dev.ID, src.ID)
	}
	for _, c := range []struct{ t, c uint16 }{{EvKey, KeyA}, {EvKey, BtnLeft}, {EvRel, RelX}, {EvRel, RelWheel}, {EvLed, ledCapsl}} {
		if !dev.Has(c.t, c.c) {
			t.Errorf("missing capability %d/%d (caps %v)", c.t, c.c, dev.Caps)
		}
	}
	if err := dev.Grab(); err != nil {
		t.Fatal("grab:", err)
	}
	defer dev.Ungrab()

	sent := []Event{
		{EvKey, KeyA, 1}, {EvSyn, SynReport, 0},
		{EvRel, RelX, 7}, {EvRel, RelY, -3}, {EvSyn, SynReport, 0},
	}
	if err := ui.Write(sent...); err != nil {
		t.Fatal(err)
	}
	var got []Event
	for len(got) < len(sent) {
		evs, err := dev.Read()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, evs...)
	}
	if !slices.Equal(got[:len(sent)], sent) {
		t.Errorf("read %v, want %v", got, sent)
	}
	keys, err := dev.ActiveKeys()
	if err != nil || !slices.Contains(keys, KeyA) {
		t.Errorf("ActiveKeys = %v, %v; want KEY_A held", keys, err)
	}

	// LED written to the evdev node must reach the uinput side.
	if err := dev.SetLED(ledCapsl, true); err != nil {
		t.Fatal(err)
	}
	ledSeen := make(chan bool, 1)
	go func() {
		for {
			evs, err := ui.Read()
			if err != nil {
				return
			}
			for _, e := range evs {
				if e.Type == EvLed && e.Code == ledCapsl && e.Value == 1 {
					ledSeen <- true
					return
				}
			}
		}
	}()
	select {
	case <-ledSeen:
	case <-time.After(2 * time.Second):
		t.Error("LED event not delivered to uinput")
	}

	// A clone of the opened device must be creatable (that's what run does).
	clone, err := Clone(dev, "hopp selftest clone")
	if err != nil {
		t.Fatal("clone:", err)
	}
	clone.Close()
	ui.Write(Event{EvKey, KeyA, 0}, Event{EvSyn, SynReport, 0})
}
