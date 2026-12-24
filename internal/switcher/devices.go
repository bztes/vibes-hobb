package switcher

import (
	"path/filepath"
	"strings"

	"github.com/bztes/vibes-hopp/internal/evdev"
)

// DeviceInfo describes an input device for configuration UIs.
type DeviceInfo struct {
	Path string // stable /dev/input/by-id or by-path link when there is one
	Name string
	Kind string // "kbd", "mouse", "kbd+mouse" or "-"
	Auto bool   // grabbed when no `device` is configured
}

// InputDevices lists the real input devices (our own clones excluded).
func InputDevices() []DeviceInfo {
	// /dev/input/eventN -> stable link; by-id is read last so it wins.
	stable := map[string]string{}
	for _, dir := range []string{"/dev/input/by-path", "/dev/input/by-id"} {
		links, _ := filepath.Glob(dir + "/*")
		for _, l := range links {
			if real, err := filepath.EvalSymlinks(l); err == nil && strings.HasPrefix(filepath.Base(real), "event") {
				stable[real] = l
			}
		}
	}
	var out []DeviceInfo
	for _, p := range evdev.List() {
		d, err := evdev.Open(p)
		if err != nil {
			continue
		}
		if strings.HasPrefix(d.Name, UinputPrefix) {
			d.Close()
			continue
		}
		var kinds []string
		if IsKeyboard(d) {
			kinds = append(kinds, "kbd")
		}
		if IsMouse(d) {
			kinds = append(kinds, "mouse")
		}
		kind := strings.Join(kinds, "+")
		if kind == "" {
			kind = "-"
		}
		path := p
		if s, ok := stable[p]; ok {
			path = s
		}
		out = append(out, DeviceInfo{Path: path, Name: d.Name, Kind: kind, Auto: Wanted(d)})
		d.Close()
	}
	return out
}
