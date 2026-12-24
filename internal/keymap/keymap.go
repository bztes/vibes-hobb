// Package keymap translates Linux evdev key codes to USB HID usages and
// parses hotkey specifications.
package keymap

import (
	"fmt"
	"strings"
)

// ModifierBits maps modifier keys to their bit in the HID modifier byte.
var ModifierBits = map[uint16]byte{
	Codes["KEY_LEFTCTRL"]:   0x01,
	Codes["KEY_LEFTSHIFT"]:  0x02,
	Codes["KEY_LEFTALT"]:    0x04,
	Codes["KEY_LEFTMETA"]:   0x08,
	Codes["KEY_RIGHTCTRL"]:  0x10,
	Codes["KEY_RIGHTSHIFT"]: 0x20,
	Codes["KEY_RIGHTALT"]:   0x40,
	Codes["KEY_RIGHTMETA"]:  0x80,
}

// MouseButtonBits maps mouse buttons to their bit in the HID button byte.
var MouseButtonBits = map[uint16]byte{
	Codes["BTN_LEFT"]:   0x01,
	Codes["BTN_RIGHT"]:  0x02,
	Codes["BTN_MIDDLE"]: 0x04,
	Codes["BTN_SIDE"]:   0x08,
	Codes["BTN_EXTRA"]:  0x10,
}

var named = map[string]byte{
	"ENTER": 0x28, "ESC": 0x29, "BACKSPACE": 0x2A, "TAB": 0x2B, "SPACE": 0x2C,
	"MINUS": 0x2D, "EQUAL": 0x2E, "LEFTBRACE": 0x2F, "RIGHTBRACE": 0x30,
	"BACKSLASH": 0x31, "SEMICOLON": 0x33, "APOSTROPHE": 0x34, "GRAVE": 0x35,
	"COMMA": 0x36, "DOT": 0x37, "SLASH": 0x38, "CAPSLOCK": 0x39,
	"SYSRQ": 0x46, "SCROLLLOCK": 0x47, "PAUSE": 0x48, "INSERT": 0x49,
	"HOME": 0x4A, "PAGEUP": 0x4B, "DELETE": 0x4C, "END": 0x4D, "PAGEDOWN": 0x4E,
	"RIGHT": 0x4F, "LEFT": 0x50, "DOWN": 0x51, "UP": 0x52,
	"NUMLOCK": 0x53, "KPSLASH": 0x54, "KPASTERISK": 0x55, "KPMINUS": 0x56,
	"KPPLUS": 0x57, "KPENTER": 0x58, "KPDOT": 0x63,
	"102ND": 0x64, "COMPOSE": 0x65, "POWER": 0x66, "KPEQUAL": 0x67,
	"OPEN": 0x74, "HELP": 0x75, "MENU": 0x76, "FRONT": 0x77, "STOP": 0x78,
	"AGAIN": 0x79, "UNDO": 0x7A, "CUT": 0x7B, "COPY": 0x7C, "PASTE": 0x7D,
	"FIND": 0x7E, "MUTE": 0x7F, "VOLUMEUP": 0x80, "VOLUMEDOWN": 0x81,
	"KPCOMMA": 0x85, "RO": 0x87, "KATAKANAHIRAGANA": 0x88, "YEN": 0x89,
	"HENKAN": 0x8A, "MUHENKAN": 0x8B, "KPJPCOMMA": 0x8C, "HANGEUL": 0x90,
	"HANJA": 0x91, "KATAKANA": 0x92, "HIRAGANA": 0x93, "ZENKAKUHANKAKU": 0x94,
}

// KeyToHID maps evdev key codes to HID Keyboard/Keypad page usages.
var KeyToHID = func() map[uint16]byte {
	m := map[uint16]byte{}
	for i, ch := range "ABCDEFGHIJKLMNOPQRSTUVWXYZ" {
		m[Codes["KEY_"+string(ch)]] = 0x04 + byte(i)
	}
	for i, ch := range "1234567890" {
		m[Codes["KEY_"+string(ch)]] = 0x1E + byte(i)
	}
	for i := 0; i < 12; i++ {
		m[Codes[fmt.Sprintf("KEY_F%d", i+1)]] = 0x3A + byte(i)
		m[Codes[fmt.Sprintf("KEY_F%d", i+13)]] = 0x68 + byte(i)
	}
	for i := 1; i <= 9; i++ {
		m[Codes[fmt.Sprintf("KEY_KP%d", i)]] = 0x59 + byte(i-1)
	}
	m[Codes["KEY_KP0"]] = 0x62
	for name, usage := range named {
		if c, ok := Codes["KEY_"+name]; ok {
			m[c] = usage
		}
	}
	return m
}()

var aliases = map[string][]string{
	"ctrl":    {"KEY_LEFTCTRL", "KEY_RIGHTCTRL"},
	"control": {"KEY_LEFTCTRL", "KEY_RIGHTCTRL"},
	"shift":   {"KEY_LEFTSHIFT", "KEY_RIGHTSHIFT"},
	"alt":     {"KEY_LEFTALT", "KEY_RIGHTALT"},
	"meta":    {"KEY_LEFTMETA", "KEY_RIGHTMETA"},
	"super":   {"KEY_LEFTMETA", "KEY_RIGHTMETA"},
	"win":     {"KEY_LEFTMETA", "KEY_RIGHTMETA"},
	"altgr":   {"KEY_RIGHTALT"},
}

// Hotkey is a combination like "ctrl+alt+k". Each token is a set of
// acceptable codes ("ctrl" = either control key). It fires on the press of a
// key that is part of the combo while every token has a key held.
type Hotkey struct {
	Spec   string
	tokens []map[uint16]bool
	all    map[uint16]bool
}

func ParseHotkey(spec string) (*Hotkey, error) {
	h := &Hotkey{Spec: spec, all: map[uint16]bool{}}
	for _, raw := range strings.Split(strings.ToLower(spec), "+") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return nil, fmt.Errorf("empty token in hotkey %q", spec)
		}
		names, ok := aliases[raw]
		if !ok {
			n := strings.ToUpper(raw)
			if !strings.HasPrefix(n, "KEY_") && !strings.HasPrefix(n, "BTN_") {
				n = "KEY_" + n
			}
			names = []string{n}
		}
		tok := map[uint16]bool{}
		for _, n := range names {
			c, ok := Codes[n]
			if !ok {
				return nil, fmt.Errorf("unknown key %q in hotkey %q", raw, spec)
			}
			tok[c] = true
			h.all[c] = true
		}
		h.tokens = append(h.tokens, tok)
	}
	return h, nil
}

// Matches reports whether pressing `pressed` (with `held` down, including
// `pressed`) completes the combo.
func (h *Hotkey) Matches(held map[uint16]bool, pressed uint16) bool {
	if !h.all[pressed] {
		return false
	}
	for _, tok := range h.tokens {
		hit := false
		for c := range tok {
			if held[c] {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	return true
}

func (h *Hotkey) String() string { return h.Spec }
