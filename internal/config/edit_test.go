package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRewrite(t *testing.T) {
	src := `# header
backend = ch9329
hotkey = ctrl+alt+k
serial = /dev/ttyUSB0
#target = raspberrypi.local:7777
#token = change-me
device = /dev/input/event3
device = /dev/input/event4
`
	got := string(Rewrite([]byte(src), map[string][]string{
		"hotkey": {"scrolllock"},
		"serial": {},                       // removed
		"target": {"pi:7777"},              // after its commented example
		"device": {"/dev/input/by-id/kbd"}, // two lines -> one
		"baud":   {"115200"},               // appended
	}))
	want := `# header
backend = ch9329
hotkey = scrolllock
#target = raspberrypi.local:7777
target = pi:7777
#token = change-me
device = /dev/input/by-id/kbd
baud = 115200
`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRewriteRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c")
	os.WriteFile(p, Rewrite(nil, map[string][]string{"token": {"a b#c"}, "device": {"/x", "/y"}}), 0o600)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg["token"][0] != "a b#c" || len(cfg["device"]) != 2 {
		t.Fatalf("%v", cfg)
	}
}

func TestValidate(t *testing.T) {
	links := map[string]string{
		"/dev/serial/by-id/usb-ch340": "/dev/ttyUSB0",
		"/dev/input/by-id/usb-kbd":    "/dev/input/event5",
		"/dev/disk/by-id/ata-x":       "/dev/sda",
	}
	resolver = func(p string) (string, error) {
		if r, ok := links[p]; ok {
			return r, nil
		}
		return "", errors.New("not found")
	}
	defer func() { resolver = filepath.EvalSymlinks }()

	ok := []map[string][]string{
		{"backend": {"net"}, "target": {"pi.local:7777"}, "token": {"s3cret"}},
		{"serial": {"/dev/serial/by-id/usb-ch340"}, "baud": {"115200"}},
		{"serial": {"/dev/ttyACM0"}},
		{"monitor-off": {"true"}},
		{"monitor-off": {"false"}},
		{"monitor-input": {"hdmi1"}},
		{"monitor-input": {"DP-1:hdmi1, HDMI-A-1:0x0f"}},
		{"monitor-input": {}},
		{"hidg-kbd": {"/dev/hidg0"}, "device": {"/dev/input/by-id/usb-kbd", "/dev/input/event9"}},
		{"hotkey": {"rightctrl+rightshift"}, "device": {}},
	}
	for _, v := range ok {
		if err := Validate(v); err != nil {
			t.Errorf("%v: %v", v, err)
		}
	}
	bad := []map[string][]string{
		{"on-switch": {"rm -rf /"}},
		{"backend": {"usb"}},
		{"hotkey": {"ctrl+nosuchkey"}},
		{"baud": {"12345"}},
		{"monitor-off": {"maybe"}},
		{"monitor-input": {"tv"}},
		{"serial": {"/dev/sda"}},
		{"serial": {"/dev/disk/by-id/ata-x"}},
		{"serial": {"/dev/../etc/shadow"}},
		{"device": {"/etc/passwd"}},
		{"hidg-kbd": {"/dev/null"}},
		{"target": {"pi.local"}},
		{"target": {"pi.local:0"}},
		{"token": {"a\nbackend = gadget"}},
		{"token": {`"quoted"`}},
		{"backend": {"net", "gadget"}},
	}
	for _, v := range bad {
		if err := Validate(v); err == nil {
			t.Errorf("%v: accepted", v)
		}
	}
}
