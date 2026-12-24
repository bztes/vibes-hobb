package dbusapi

import (
	"bufio"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/godbus/dbus/v5"
)

type fakeAuthority struct{}

type subject struct {
	Kind    string
	Details map[string]dbus.Variant
}

type result struct {
	Authorized, Challenge bool
	Details               map[string]string
}

// Allows switching, and the settings only if a prompt may be shown.
func (f fakeAuthority) CheckAuthorization(s subject, action string, _ map[string]string, flags uint32, _ string) (result, *dbus.Error) {
	name, _ := s.Details["name"].Value().(string)
	ok := s.Kind == "system-bus-name" && strings.HasPrefix(name, ":") &&
		(action == actionSwitch || action == actionConfigure && flags == 1)
	return result{Authorized: ok, Details: map[string]string{}}, nil
}

type fakeConfig struct{ sets atomic.Int32 }

func (c *fakeConfig) Get() map[string][]string      { return map[string][]string{"token": {"secret"}} }
func (c *fakeConfig) Set(map[string][]string) error { c.sets.Add(1); return nil }

func TestAuthorization(t *testing.T) {
	cmd := exec.Command("dbus-daemon", "--session", "--nofork", "--print-address")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skip("no dbus-daemon:", err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	addr, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", strings.TrimSpace(addr))
	t.Setenv("HOPP_BUS", "")

	cfg := &fakeConfig{}
	srv, err := Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	client, err := dbus.ConnectSystemBus()
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	call := func(method string, flags dbus.Flags, args ...any) string {
		// Built by hand because Object.Call drops the interactive flag.
		msg := &dbus.Message{Type: dbus.TypeMethodCall, Flags: flags, Body: args,
			Headers: map[dbus.HeaderField]dbus.Variant{
				dbus.FieldDestination: dbus.MakeVariant(BusName),
				dbus.FieldPath:        dbus.MakeVariant(Path),
				dbus.FieldInterface:   dbus.MakeVariant(Interface),
				dbus.FieldMember:      dbus.MakeVariant(method),
			}}
		if len(args) > 0 {
			msg.Headers[dbus.FieldSignature] = dbus.MakeVariant(dbus.SignatureOf(args...))
		}
		if err := (<-client.Send(msg, make(chan *dbus.Call, 1)).Done).Err; err != nil {
			return err.Error()
		}
		return ""
	}
	const prompt = dbus.FlagAllowInteractiveAuthorization
	values := map[string][]string{"hotkey": {"f13"}}

	// Without polkit everything is refused.
	for _, got := range []string{call("Toggle", 0), call("GetConfig", prompt), call("SetConfig", prompt, values)} {
		if !strings.Contains(got, "cannot check authorization") {
			t.Errorf("without polkit: got %q", got)
		}
	}

	pk, err := dbus.ConnectSystemBus()
	if err != nil {
		t.Fatal(err)
	}
	defer pk.Close()
	if err := pk.Export(fakeAuthority{}, "/org/freedesktop/PolicyKit1/Authority", "org.freedesktop.PolicyKit1.Authority"); err != nil {
		t.Fatal(err)
	}
	if _, err := pk.RequestName("org.freedesktop.PolicyKit1", 0); err != nil {
		t.Fatal(err)
	}

	// Authorized, so these get as far as the missing switcher.
	for _, got := range []string{call("Toggle", 0), call("SetMode", 0, "remote")} {
		if got == "" || strings.Contains(got, "authoriz") {
			t.Errorf("switching: got %q", got)
		}
	}
	for _, got := range []string{call("GetConfig", 0), call("SetConfig", 0, values)} {
		if got != "not authorized" {
			t.Errorf("settings without a prompt: got %q", got)
		}
	}
	if cfg.sets.Load() != 0 {
		t.Error("unauthorized SetConfig was applied")
	}
	for _, got := range []string{call("GetConfig", prompt), call("SetConfig", prompt, values)} {
		if got != "" {
			t.Errorf("settings with a prompt: got %q", got)
		}
	}
	if cfg.sets.Load() != 1 {
		t.Errorf("SetConfig applied %d times, want 1", cfg.sets.Load())
	}
}
