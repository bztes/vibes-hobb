// A software KVM. Press a hotkey and this PC's keyboard and mouse
// drive another PC as a USB HID keyboard/mouse; press it again to come back.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/bztes/vibes-hopp/internal/config"
	"github.com/bztes/vibes-hopp/internal/dbusapi"
	"github.com/bztes/vibes-hopp/internal/ddc"
	"github.com/bztes/vibes-hopp/internal/evdev"
	"github.com/bztes/vibes-hopp/internal/keymap"
	"github.com/bztes/vibes-hopp/internal/relay"
	"github.com/bztes/vibes-hopp/internal/sink"
	"github.com/bztes/vibes-hopp/internal/switcher"
)

var version = "dev"

const defaultConfig = "/etc/hopp.conf"

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func usage() {
	fmt.Fprintf(os.Stderr, `hopp %s - software KVM over USB HID

usage:
  hopp run [flags]            grab keyboards/mice, switch with the hotkey
  hopp relay [flags]          run on a USB-gadget board plugged into the target PC
  hopp list                   list input devices (* = grabbed by default)
  hopp monitors               list external monitors and their current input
  hopp ch9329-baud [flags]    change the CH9329's UART baud rate
  hopp version

Run 'hopp <command> -h' for flags. 'run' and 'relay' also read
%s (key = value, same names as the flags).
`, version, defaultConfig)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "run":
		err = cmdRun(args)
	case "relay":
		err = cmdRelay(args)
	case "list":
		cmdList()
	case "monitors":
		cmdMonitors()
	case "ch9329-baud":
		err = cmdBaud(args)
	case "version", "--version":
		fmt.Println(version)
	case "-h", "--help", "help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "hopp:", err)
		os.Exit(1)
	}
}

// parse applies the config file first, then command-line flags on top.
func parse(fs *flag.FlagSet, args []string) error {
	cfgPath := configPath(args)
	explicit := cfgPath != defaultConfig
	fs.String("config", defaultConfig, "config file")
	if cfg, err := config.Load(cfgPath); err == nil {
		for k, vs := range cfg {
			if fs.Lookup(k) == nil {
				continue // belongs to another command (run vs relay)
			}
			for _, v := range vs {
				if err := fs.Set(k, v); err != nil {
					return fmt.Errorf("%s: %s: %w", cfgPath, k, err)
				}
			}
		}
	} else if explicit || !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return fs.Parse(args)
}

// configPath returns the --config argument, or the default.
func configPath(args []string) string {
	p := defaultConfig
	for i, a := range args {
		if v, ok := strings.CutPrefix(a, "--config="); ok {
			p = v
		} else if (a == "--config" || a == "-config") && i+1 < len(args) {
			p = args[i+1]
		}
	}
	return p
}

func setupLog(verbose bool) {
	lvl := slog.LevelInfo
	if verbose {
		lvl = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl})))
}

// runSettings are the options of `hopp run`.
type runSettings struct {
	backend, hotkey, onSwitch          string
	serial, hidgKbd, hidgMouse, target string
	token                              string
	baud                               int
	devices                            multi
	monitorOff                         bool
	monitorInput                       string
	noDBus, verbose                    bool
}

// loadRun reads the config file and flags. quiet is used for reloads, where
// a parse error must be returned instead of exiting.
func loadRun(args []string, quiet bool) (*runSettings, error) {
	st := &runSettings{}
	mode := flag.ExitOnError
	if quiet {
		mode = flag.ContinueOnError
	}
	fs := flag.NewFlagSet("run", mode)
	if quiet {
		fs.SetOutput(io.Discard)
	}
	fs.StringVar(&st.backend, "backend", "ch9329", "ch9329 | gadget | net")
	fs.StringVar(&st.hotkey, "hotkey", "ctrl+alt+k", "toggle combo, e.g. ctrl+alt+k, rightctrl+rightshift, scrolllock")
	fs.Var(&st.devices, "device", "input device to grab (repeatable; default: autodetect + hotplug)")
	fs.StringVar(&st.onSwitch, "on-switch", "", "shell command run after each switch ($HOPP_MODE = local|remote)")
	fs.BoolVar(&st.monitorOff, "monitor-off", false, "turn this PC's monitors off in remote mode (done by the GNOME extension)")
	fs.StringVar(&st.monitorInput, "monitor-input", "", "switch monitors to this input in remote mode, e.g. hdmi1 or DP-1:hdmi1,DP-2:dp2")
	fs.StringVar(&st.serial, "serial", "/dev/ttyUSB0", "ch9329: serial port")
	fs.IntVar(&st.baud, "baud", 9600, "ch9329: baud rate")
	fs.StringVar(&st.hidgKbd, "hidg-kbd", "/dev/hidg0", "gadget: keyboard node")
	fs.StringVar(&st.hidgMouse, "hidg-mouse", "/dev/hidg1", "gadget: mouse node")
	fs.StringVar(&st.target, "target", "", "net: relay address host:port")
	fs.StringVar(&st.token, "token", os.Getenv("HOPP_TOKEN"), "net: shared secret (or $HOPP_TOKEN)")
	fs.BoolVar(&st.noDBus, "no-dbus", false, "do not register on the system bus")
	fs.BoolVar(&st.verbose, "verbose", false, "debug logging")
	if err := parse(fs, args); err != nil {
		return nil, err
	}
	return st, nil
}

// build checks the settings and creates the hotkey and the output driver
// (without opening it).
func (st *runSettings) build() (*keymap.Hotkey, sink.Driver, error) {
	hk, err := keymap.ParseHotkey(st.hotkey)
	if err != nil {
		return nil, nil, err
	}
	if _, err := ddc.ParseRules(st.monitorInput); err != nil {
		return nil, nil, fmt.Errorf("monitor-input: %w", err)
	}
	switch st.backend {
	case "ch9329":
		return hk, &sink.CH9329{Path: st.serial, Baud: st.baud}, nil
	case "gadget":
		return hk, &sink.Gadget{KbdPath: st.hidgKbd, MousePath: st.hidgMouse}, nil
	case "net":
		if st.target == "" {
			return nil, nil, errors.New("backend net needs a target (host:port)")
		}
		return hk, &sink.Net{Addr: st.target, Token: st.token}, nil
	}
	return nil, nil, fmt.Errorf("unknown backend %q", st.backend)
}

// daemonConfig lets the D-Bus interface read and change the settings.
type daemonConfig struct {
	mu     sync.Mutex
	args   []string
	path   string
	cur    *runSettings
	reload chan *runSettings
}

func (c *daemonConfig) Get() map[string][]string {
	c.mu.Lock()
	st := c.cur
	c.mu.Unlock()
	devs := []string(st.devices)
	if devs == nil {
		devs = []string{}
	}
	return map[string][]string{
		"backend":       {st.backend},
		"hotkey":        {st.hotkey},
		"monitor-off":   {strconv.FormatBool(st.monitorOff)},
		"monitor-input": {st.monitorInput},
		"serial":        {st.serial},
		"baud":          {strconv.Itoa(st.baud)},
		"hidg-kbd":      {st.hidgKbd},
		"hidg-mouse":    {st.hidgMouse},
		"target":        {st.target},
		"token":         {st.token},
		"device":        devs,
	}
}

// Set validates values, saves them to the config file and reloads. If the
// resulting configuration doesn't work, the old file is put back.
func (c *daemonConfig) Set(values map[string][]string) error {
	if err := config.Validate(values); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	old, err := os.ReadFile(c.path)
	if err != nil {
		return err
	}
	updated := config.Rewrite(old, values)
	if bytes.Equal(updated, old) {
		return nil
	}
	if err := os.WriteFile(c.path, updated, 0o600); err != nil {
		return err
	}
	st, err := loadRun(c.args, true)
	if err == nil {
		_, _, err = st.build()
	}
	if err != nil {
		if rerr := os.WriteFile(c.path, old, 0o600); rerr != nil {
			slog.Error("cannot restore config", "path", c.path, "err", rerr)
		}
		return err
	}
	slog.Info("config changed over D-Bus", "path", c.path)
	c.cur = st
	select { // only the newest pending reload matters
	case <-c.reload:
	default:
	}
	c.reload <- st
	return nil
}

func cmdRun(args []string) error {
	st, err := loadRun(args, false)
	if err != nil {
		return err
	}
	setupLog(st.verbose)
	hk, drv, err := st.build()
	if err != nil {
		return err
	}
	cfg := &daemonConfig{args: args, path: configPath(args), cur: st, reload: make(chan *runSettings, 1)}

	var srv *dbusapi.Server
	if !st.noDBus {
		srv, err = dbusapi.Start(cfg)
		if err != nil {
			slog.Warn("D-Bus disabled", "err", err)
			srv = nil
		} else {
			defer srv.Close()
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	for {
		var paths []string
		if len(st.devices) > 0 {
			paths = st.devices
		}
		sw := switcher.New(sink.New(drv), hk, paths, st.onSwitch)
		if srv != nil {
			srv.Attach(sw, st.backend, hk.String(), st.monitorOff)
		}
		var inputs *ddc.Switcher
		if rules, _ := ddc.ParseRules(st.monitorInput); len(rules) > 0 { // checked by build
			inputs = ddc.NewSwitcher(rules)
			sw.OnMode = func(mode string) { inputs.Switch(mode == switcher.Remote) }
		}
		runCtx, cancel := context.WithCancel(ctx)
		next := make(chan *runSettings, 1)
		go func() {
			select {
			case n := <-cfg.reload:
				next <- n
				cancel()
			case <-runCtx.Done():
			}
		}()
		err := sw.Run(runCtx)
		cancel()
		if inputs != nil {
			inputs.Close()
		}
		if err != nil || ctx.Err() != nil {
			return err
		}
		select {
		case st = <-next:
		default:
			return nil
		}
		if hk, drv, err = st.build(); err != nil {
			return err
		}
		slog.Info("restarting with new settings", "backend", st.backend, "hotkey", st.hotkey)
	}
}

func cmdRelay(args []string) error {
	fs := flag.NewFlagSet("relay", flag.ExitOnError)
	listen := fs.String("listen", ":7777", "listen address")
	token := fs.String("token", os.Getenv("HOPP_TOKEN"), "shared secret (or $HOPP_TOKEN)")
	hidgKbd := fs.String("hidg-kbd", "/dev/hidg0", "keyboard node")
	hidgMouse := fs.String("hidg-mouse", "/dev/hidg1", "mouse node")
	verbose := fs.Bool("verbose", false, "debug logging")
	if err := parse(fs, args); err != nil {
		return err
	}
	setupLog(*verbose)
	if *token == "" {
		slog.Warn("no token set: anyone who can reach this port can type on the target PC")
	}
	return relay.Serve(*listen, *token, *hidgKbd, *hidgMouse)
}

func cmdList() {
	found := false
	for _, p := range evdev.List() {
		d, err := evdev.Open(p)
		if err != nil {
			fmt.Printf("  %-20s <%v>\n", p, errors.Unwrap(err))
			continue
		}
		found = true
		var kinds []string
		if switcher.IsKeyboard(d) {
			kinds = append(kinds, "kbd")
		}
		if switcher.IsMouse(d) {
			kinds = append(kinds, "mouse")
		}
		kind := strings.Join(kinds, "+")
		if kind == "" {
			kind = "-"
		}
		mark := " "
		if switcher.Wanted(d) {
			mark = "*"
		}
		fmt.Printf("%s %-20s %-10s %s\n", mark, p, kind, d.Name)
		d.Close()
	}
	if !found {
		fmt.Println("no readable input devices (try sudo)")
		return
	}
	fmt.Println("\n* = grabbed automatically when no --device is given")
}

func cmdMonitors() {
	ms := ddc.Monitors()
	if len(ms) == 0 {
		fmt.Println("no external monitors found")
	}
	for _, m := range ms {
		in, err := m.Input()
		if err != nil {
			fmt.Printf("%-12s <%v>\n", m.Connector, err)
			continue
		}
		fmt.Printf("%-12s %s\n", m.Connector, ddc.InputName(in))
	}
}

func cmdBaud(args []string) error {
	fs := flag.NewFlagSet("ch9329-baud", flag.ExitOnError)
	serial := fs.String("serial", "/dev/ttyUSB0", "serial port")
	baud := fs.Int("baud", 9600, "current baud rate")
	newBaud := fs.Int("new-baud", 115200, "new baud rate")
	fs.Parse(args)
	if err := sink.CH9329SetBaud(*serial, *baud, *newBaud); err != nil {
		return err
	}
	fmt.Printf("done; the CH9329 now talks at %d baud (power-cycle it if it does not respond)\n", *newBaud)
	return nil
}
