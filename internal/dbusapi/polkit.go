package dbusapi

import (
	"fmt"

	"github.com/godbus/dbus/v5"
)

// Actions defined in dist/org.hopp.daemon.policy.
const (
	actionSwitch    = "org.hopp.daemon.switch"
	actionConfigure = "org.hopp.daemon.configure"
)

// checkPolkit asks polkit whether the sender of msg may perform action. It
// waits for the password prompt, if polkit shows one; that only happens if the
// caller allows it with the message's interactive-authorization flag.
func checkPolkit(conn *dbus.Conn, msg dbus.Message, action string) error {
	sender, ok := msg.Headers[dbus.FieldSender].Value().(string)
	if !ok {
		return fmt.Errorf("not authorized: unknown sender")
	}
	subject := struct {
		Kind    string
		Details map[string]dbus.Variant
	}{"system-bus-name", map[string]dbus.Variant{"name": dbus.MakeVariant(sender)}}
	var flags uint32
	if msg.Flags&dbus.FlagAllowInteractiveAuthorization != 0 {
		flags = 1 // AllowUserInteraction
	}
	var res struct {
		Authorized, Challenge bool
		Details               map[string]string
	}
	err := conn.Object("org.freedesktop.PolicyKit1", "/org/freedesktop/PolicyKit1/Authority").
		Call("org.freedesktop.PolicyKit1.Authority.CheckAuthorization", 0,
			subject, action, map[string]string{}, flags, "").Store(&res)
	if err != nil {
		return fmt.Errorf("cannot check authorization: %w", err)
	}
	if !res.Authorized {
		return fmt.Errorf("not authorized")
	}
	return nil
}
