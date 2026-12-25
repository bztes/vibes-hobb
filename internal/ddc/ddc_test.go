package ddc

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestParseRules(t *testing.T) {
	rs, err := ParseRules("dp1, HDMI-A-1:HDMI2,DP-2:0x90")
	if err != nil {
		t.Fatal(err)
	}
	for conn, want := range map[string]byte{"DP-1": 0x0F, "HDMI-A-1": 0x12, "dp-2": 0x90} {
		if v, ok := rs.input(conn); !ok || v != want {
			t.Errorf("%s = %#x %v, want %#x", conn, v, ok, want)
		}
	}
	rs, _ = ParseRules("DP-1:hdmi1")
	if _, ok := rs.input("DP-2"); ok {
		t.Error("rule for DP-1 applied to DP-2")
	}
	if rs, err := ParseRules(""); err != nil || rs != nil {
		t.Error("empty must mean off")
	}
	for _, s := range []string{"hdmi", "0", "256", "dp1,", ":dp1", "DP-1:", "dp1,dp2", "DP-1:dp1,dp-1:dp2"} {
		if _, err := ParseRules(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestProtocol(t *testing.T) {
	if got := message(0x01, 0x60); !bytes.Equal(got, []byte{0x51, 0x82, 0x01, 0x60, 0xDC}) {
		t.Errorf("get = % x", got)
	}
	if got := message(0x03, 0x60, 0, 0x11); !bytes.Equal(got, []byte{0x51, 0x84, 0x03, 0x60, 0x00, 0x11, 0xC9}) {
		t.Errorf("set = % x", got)
	}
	reply := func(result, cur byte) []byte {
		b := []byte{0x6E, 0x88, 0x02, result, 0x60, 0x00, 0x00, 0x12, 0x00, cur}
		return append(b, checksum(replySeed, b))
	}
	if v, err := parseReply(reply(0, 0x0F)); err != nil || v != 0x0F {
		t.Errorf("%#x %v", v, err)
	}
	broken := reply(0, 0x0F)
	broken[9] = 0x11
	for _, b := range [][]byte{reply(1, 0x0F), reply(0, 0), broken, make([]byte, 11)} {
		if _, err := parseReply(b); err == nil {
			t.Errorf("% x accepted", b)
		}
	}
}

func TestMonitors(t *testing.T) {
	root := t.TempDir()
	add := func(name, status string) string {
		d := filepath.Join(root, name)
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "status"), []byte(status+"\n"), 0o644)
		return d
	}
	bus := filepath.Join(root, "bus")
	os.MkdirAll(filepath.Join(bus, "i2c-3"), 0o755)
	dp := add("card1-DP-1", "connected")
	os.Mkdir(filepath.Join(dp, "i2c-8"), 0o755)
	os.Symlink(filepath.Join(bus, "i2c-3"), filepath.Join(dp, "ddc"))
	os.Symlink(filepath.Join(bus, "i2c-3"), filepath.Join(add("card1-HDMI-A-1", "connected"), "ddc"))
	os.Mkdir(filepath.Join(add("card1-DP-2", "disconnected"), "i2c-9"), 0o755)
	os.Mkdir(filepath.Join(add("card1-eDP-1", "connected"), "i2c-7"), 0o755)
	add("card1-DP-3", "connected") // no bus

	want := []Monitor{{"DP-1", "/dev/i2c-8"}, {"HDMI-A-1", "/dev/i2c-3"}}
	if got := monitors(root); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func fake(rules string, state map[Monitor]byte) *Switcher {
	rs, _ := ParseRules(rules)
	s := newSwitcher(rs)
	s.pause = 0
	s.list = func() (ms []Monitor) {
		for m := range state {
			ms = append(ms, m)
		}
		return ms
	}
	s.get = func(m Monitor) (byte, error) { return state[m], nil }
	s.set = func(m Monitor, v byte) error { state[m] = v; return nil }
	return s
}

func TestSwitchAndBack(t *testing.T) {
	a, b := Monitor{"DP-1", "a"}, Monitor{"DP-2", "b"}
	state := map[Monitor]byte{a: 0x0F, b: 0x10}
	s := fake("DP-1:hdmi1", state)
	s.toRemote()
	if state[a] != 0x11 || state[b] != 0x10 {
		t.Fatalf("remote: %v", state)
	}
	s.toLocal()
	if state[a] != 0x0F || state[b] != 0x10 {
		t.Fatalf("local: %v", state)
	}
	state[a] = 0x12 // changed by hand: not ours to undo
	s.toLocal()
	if state[a] != 0x12 {
		t.Error("changed a monitor that was not switched")
	}
}

func TestUnreadableIsLeftAlone(t *testing.T) {
	a := Monitor{"DP-1", "a"}
	state := map[Monitor]byte{a: 0x0F}
	s := fake("hdmi1", state)
	s.get = func(Monitor) (byte, error) { return 0, errors.New("no reply") }
	s.toRemote()
	s.toLocal()
	if state[a] != 0x0F {
		t.Error("switched without knowing the way back")
	}
}

func TestRetryAndClose(t *testing.T) {
	a := Monitor{"DP-1", "a"}
	state := map[Monitor]byte{a: 0x0F}
	s := fake("hdmi1", state)
	set, fails := s.set, 2
	s.set = func(m Monitor, v byte) error {
		if fails > 0 {
			fails--
			return errors.New("busy")
		}
		return set(m, v)
	}
	go s.run()
	s.Switch(true)
	s.Close()
	if state[a] != 0x11 {
		t.Errorf("Close did not wait for the switch: %v", state)
	}
}
