package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bztes/vibes-hopp/internal/ddc"
	"github.com/bztes/vibes-hopp/internal/keymap"
)

// Editable lists the keys that may be changed over D-Bus. `on-switch` is
// deliberately missing: it runs a shell command as root.
var Editable = []string{
	"backend", "hotkey", "serial", "baud", "hidg-kbd", "hidg-mouse",
	"target", "token", "device", "monitor-off", "monitor-input",
}

// Bauds are the UART rates the CH9329 supports.
var Bauds = []int{9600, 19200, 38400, 57600, 115200}

var (
	hidgRe   = regexp.MustCompile(`^/dev/hidg[0-9]+$`)
	eventRe  = regexp.MustCompile(`^/dev/input/event[0-9]+$`)
	ttyRe    = regexp.MustCompile(`^/dev/tty[A-Za-z0-9]+$`)
	resolver = filepath.EvalSymlinks // replaced in tests
)

// Validate checks values for the Editable keys. An empty slice means "remove
// the key" (back to the default). Paths must name the kind of device the key
// is for, so a bad value can never make the daemon write to e.g. a disk.
func Validate(values map[string][]string) error {
	for k, vs := range values {
		if !slices.Contains(Editable, k) {
			return fmt.Errorf("%s cannot be changed over D-Bus", k)
		}
		if k != "device" && len(vs) > 1 {
			return fmt.Errorf("%s takes a single value", k)
		}
		for _, v := range vs {
			if err := validateOne(k, v); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
	}
	return nil
}

func validateOne(k, v string) error {
	if v == "" {
		return errors.New("empty value")
	}
	if strings.ContainsAny(v, "\n\r\x00") {
		return errors.New("contains a line break")
	}
	if v != strings.TrimSpace(v) || strings.ContainsAny(v[:1]+v[len(v)-1:], `"'`) {
		return errors.New("must not start or end with spaces or quotes")
	}
	switch k {
	case "backend":
		if v != "ch9329" && v != "gadget" && v != "net" {
			return fmt.Errorf("unknown backend %q", v)
		}
	case "hotkey":
		_, err := keymap.ParseHotkey(v)
		return err
	case "monitor-off":
		if v != "true" && v != "false" {
			return fmt.Errorf("%q is not true or false", v)
		}
	case "monitor-input":
		_, err := ddc.ParseRules(v)
		return err
	case "baud":
		n, err := strconv.Atoi(v)
		if err != nil || !slices.Contains(Bauds, n) {
			return fmt.Errorf("unsupported baud rate %q", v)
		}
	case "serial":
		return devicePath(v, ttyRe, "a serial port (/dev/tty*)")
	case "hidg-kbd", "hidg-mouse":
		return devicePath(v, hidgRe, "a HID gadget node (/dev/hidgN)")
	case "device":
		return devicePath(v, eventRe, "an input device (/dev/input/...)")
	case "target":
		host, port, err := net.SplitHostPort(v)
		if err != nil {
			return err
		}
		if host == "" {
			return errors.New("missing host")
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("invalid port %q", port)
		}
	}
	return nil
}

// devicePath accepts a path under /dev whose final target matches re. A path
// that doesn't exist yet (unplugged device) must itself match re.
func devicePath(v string, re *regexp.Regexp, what string) error {
	if !filepath.IsAbs(v) || filepath.Clean(v) != v || !strings.HasPrefix(v, "/dev/") {
		return fmt.Errorf("%q is not %s", v, what)
	}
	real, err := resolver(v)
	if err != nil {
		real = v
	}
	if !re.MatchString(real) {
		return fmt.Errorf("%q is not %s", v, what)
	}
	return nil
}

// Rewrite returns src with the given keys replaced, keeping comments and the
// order of everything else. An existing line is replaced in place; otherwise a
// commented-out example (`#key = ...`) is followed by the new line; otherwise
// it is appended. An empty slice removes the key.
func Rewrite(src []byte, set map[string][]string) []byte {
	lines := strings.SplitAfter(string(src), "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	emit := func(k string) []string {
		var out []string
		for _, v := range set[k] {
			out = append(out, k+" = "+v+"\n")
		}
		return out
	}
	done := map[string]bool{}
	var out []string
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t != "" && !strings.HasPrefix(t, "#") {
			k, _, _ := strings.Cut(t, "=")
			k = strings.TrimSpace(k)
			if _, ok := set[k]; ok {
				if !done[k] {
					out = append(out, emit(k)...)
					done[k] = true
				}
				continue
			}
		}
		if !strings.HasSuffix(l, "\n") {
			l += "\n"
		}
		out = append(out, l)
	}
	for _, k := range sortedKeys(set) {
		if done[k] || len(set[k]) == 0 {
			continue
		}
		at := -1
		for i, l := range out {
			if ck, ok := commentedKey(l); ok && ck == k {
				at = i
				break
			}
		}
		if at < 0 {
			out = append(out, emit(k)...)
		} else {
			out = slices.Insert(out, at+1, emit(k)...)
		}
	}
	var b bytes.Buffer
	for _, l := range out {
		b.WriteString(l)
	}
	return b.Bytes()
}

func commentedKey(l string) (string, bool) {
	t := strings.TrimSpace(l)
	if !strings.HasPrefix(t, "#") {
		return "", false
	}
	k, _, ok := strings.Cut(strings.TrimSpace(t[1:]), "=")
	if !ok {
		return "", false
	}
	k = strings.TrimSpace(k)
	return k, k != "" && !strings.ContainsAny(k, " \t")
}

func sortedKeys(m map[string][]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}
