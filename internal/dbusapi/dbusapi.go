// Package dbusapi exposes the switcher on the system bus:
//
//	name      org.hopp.Daemon
//	object    /org/hopp/Daemon
//	interface org.hopp.Daemon1
//	  methods    Toggle(), SetMode(s mode)          mode = "local" | "remote"
//	             GetConfig() -> a{sas}              current settings
//	             SetConfig(a{sas} values)           validate, save, reload
//	             ListInputDevices() -> a(sssb)      path, name, kind, auto
//	  properties Mode s, Connected b, Backend s, Hotkey s, Devices as,
//	             MonitorOff b
//	             (PropertiesChanged is emitted)
//
// Everyone may read the properties and list devices. Switching and the
// settings are authorized by polkit (see polkit.go).
package dbusapi

import (
	"fmt"
	"log/slog"
	"os"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"

	"github.com/bztes/vibes-hopp/internal/switcher"
)

const (
	BusName   = "org.hopp.Daemon"
	Path      = dbus.ObjectPath("/org/hopp/Daemon")
	Interface = "org.hopp.Daemon1"
)

// Config is implemented by the daemon to read and change its settings.
type Config interface {
	Get() map[string][]string
	Set(values map[string][]string) error
}

type Server struct {
	conn  *dbus.Conn
	props *prop.Properties

	mu sync.Mutex
	sw *switcher.Switcher
}

type methods struct {
	s   *Server
	cfg Config
	// authorize reports whether the sender of msg may perform a polkit action.
	authorize func(msg dbus.Message, action string) error
}

func dbusErr(err error) *dbus.Error {
	return dbus.NewError(Interface+".Error", []any{err.Error()})
}

func (m methods) switcher() *switcher.Switcher {
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	return m.s.sw
}

func (m methods) Toggle(msg dbus.Message) *dbus.Error { return m.SetMode(msg, "") }

func (m methods) SetMode(msg dbus.Message, mode string) *dbus.Error {
	if err := m.authorize(msg, actionSwitch); err != nil {
		return dbusErr(err)
	}
	sw := m.switcher()
	if sw == nil {
		return dbusErr(switcher.ErrNotRunning)
	}
	if err := sw.SetMode(mode); err != nil {
		return dbusErr(err)
	}
	return nil
}

func (m methods) GetConfig(msg dbus.Message) (map[string][]string, *dbus.Error) {
	if err := m.authorize(msg, actionConfigure); err != nil {
		return nil, dbusErr(err)
	}
	return m.cfg.Get(), nil
}

func (m methods) SetConfig(msg dbus.Message, values map[string][]string) *dbus.Error {
	if err := m.authorize(msg, actionConfigure); err != nil {
		return dbusErr(err)
	}
	if err := m.cfg.Set(values); err != nil {
		return dbusErr(err)
	}
	return nil
}

type deviceRow struct {
	Path, Name, Kind string
	Auto             bool
}

func (m methods) ListInputDevices() ([]deviceRow, *dbus.Error) {
	rows := []deviceRow{}
	for _, d := range switcher.InputDevices() {
		rows = append(rows, deviceRow{d.Path, d.Name, d.Kind, d.Auto})
	}
	return rows, nil
}

// Start connects to the system bus and exports the interface.
func Start(cfg Config) (*Server, error) {
	connect, polkit := dbus.ConnectSystemBus, true
	if os.Getenv("HOPP_BUS") == "session" { // for development/testing
		connect, polkit = dbus.ConnectSessionBus, false // private to its user
	}
	conn, err := connect()
	if err != nil {
		return nil, err
	}
	reply, err := conn.RequestName(BusName, dbus.NameFlagDoNotQueue)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		conn.Close()
		return nil, fmt.Errorf("bus name %s already taken (another hopp running?)", BusName)
	}
	s := &Server{conn: conn}
	m := methods{s: s, cfg: cfg, authorize: func(msg dbus.Message, action string) error {
		if !polkit {
			return nil
		}
		return checkPolkit(conn, msg, action)
	}}
	if err := conn.Export(m, Path, Interface); err != nil {
		conn.Close()
		return nil, err
	}
	ro := func(v any) *prop.Prop { return &prop.Prop{Value: v, Emit: prop.EmitTrue} }
	props, err := prop.Export(conn, Path, prop.Map{Interface: {
		"Mode":       ro(switcher.Local),
		"Connected":  ro(false),
		"Backend":    ro(""),
		"Hotkey":     ro(""),
		"Devices":    ro([]string{}),
		"MonitorOff": ro(false),
	}})
	if err != nil {
		conn.Close()
		return nil, err
	}
	s.props = props
	node := &introspect.Node{
		Name: string(Path),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{Name: Interface, Methods: introspect.Methods(m), Properties: props.Introspection(Interface)},
		},
	}
	if err := conn.Export(introspect.NewIntrospectable(node), Path, "org.freedesktop.DBus.Introspectable"); err != nil {
		conn.Close()
		return nil, err
	}
	slog.Info("D-Bus interface ready", "name", BusName)
	return s, nil
}

// Attach makes sw the switcher that Toggle/SetMode act on and publishes its
// static settings. Called again after every config reload.
func (s *Server) Attach(sw *switcher.Switcher, backend, hotkey string, monitorOff bool) {
	s.mu.Lock()
	s.sw = sw
	s.mu.Unlock()
	s.set("Backend", backend)
	s.set("Hotkey", hotkey)
	s.set("MonitorOff", monitorOff)
	sw.OnChange = s.Update
}

func (s *Server) set(name string, v any) {
	cur, err := s.props.Get(Interface, name)
	if err == nil && fmt.Sprint(cur.Value()) == fmt.Sprint(v) {
		return
	}
	s.props.SetMust(Interface, name, v) // internal setter: bypasses read-only, emits change
}

// Update publishes a new status (emits PropertiesChanged for changed values).
func (s *Server) Update(st switcher.Status) {
	devs := st.Devices
	if devs == nil {
		devs = []string{}
	}
	s.set("Mode", st.Mode)
	s.set("Connected", st.Connected)
	s.set("Devices", devs)
}

func (s *Server) Close() { s.conn.Close() }
