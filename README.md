# Hopp

A software KVM switch for Linux. Press a hotkey and your keyboard and mouse
stop controlling this PC. Instead they drive a second PC, which sees them as a
USB keyboard and mouse. Press the hotkey again and control comes back.

Unlike a hardware KVM, nothing is ever unplugged or re-enumerated:

- **Your real devices stay connected to this PC.** They are grabbed
  exclusively (`EVIOCGRAB`) and mirrored through a `uinput` clone, so in
  local mode the desktop sees normal devices.
- **The virtual HID device stays connected to the other PC.** It's always
  there, so a switch takes effect on the very next keystroke.

```
 keyboard ─┐                          ┌─► uinput clone ─► this PC   (local)
 mouse ────┴─► evdev grab ─► hopp ┤
                                      └─► USB HID ─────► other PC  (remote)
```

hopp has two parts:

- **`hopp`** is a Go daemon running as a systemd service. It handles the
  grabbing, the hotkey and the USB output, and exposes its state on the
  system D-Bus. The hotkey keeps working on the lock screen, in a TTY, and
  when GNOME Shell restarts.
- **GNOME Shell extension** (optional): a top-bar indicator showing which PC
  has control, a toggle switch, and an on-screen notification on every switch.

## Install

On Arch Linux (x86_64 or aarch64):

```sh
cd packaging/arch
makepkg -si          # builds hopp + gnome-shell-extension-hopp
```

Elsewhere, `make build && sudo make install` installs the same
files. Then follow one of the setups below.

## Setups

There are three setups. They differ only in how the keyboard and mouse
reports reach the other PC (the `backend` setting).

| setup | you need | best for |
|-------|----------|----------|
| [1. CH9329 cable](#setup-1-ch9329-cable-backend--ch9329) | A "CH9329 + CH340" USB-to-HID cable (about €5–15) | Most desktops and laptops. Easiest, and the other PC needs no drivers. |
| [2. Local USB gadget](#setup-2-local-usb-gadget-backend--gadget) | This machine has a USB device controller (`ls /sys/class/udc` lists something) | Running hopp directly on a Raspberry Pi or similar board |
| [3. Network relay](#setup-3-network-relay-backend--net) | A Raspberry Pi 4/5 or Zero 2 W plugged into the other PC, reachable over the network | When a cable from this PC to the other PC isn't practical |

A normal PC's USB ports can only be the host end of a connection, which is why
setups 1 and 3 need a bridge in between.

The default hotkey is **Ctrl+Alt+K** in every setup. On GNOME, also enable the
[extension](#gnome-shell-extension).

### Setup 1: CH9329 cable (`backend = ch9329`)

```
 this PC ──USB── CH340 ═cable═ CH9329 ──USB── other PC
```

Plug the CH340 end into this PC and the CH9329 end into the other PC.

```sh
ls /dev/serial/by-id/                    # find the CH340
sudoedit /etc/hopp.conf             # backend = ch9329, serial = /dev/serial/by-id/...
sudo hopp list                      # * marks the devices that will be grabbed
sudo systemctl enable --now hopp
```

**Faster mouse.** The chip ships at 9600 baud, which gives about 85 mouse
updates per second. To switch it to 115200 baud once:

```sh
sudo systemctl stop hopp
sudo hopp ch9329-baud --serial /dev/ttyUSB0 --baud 9600 --new-baud 115200
sudoedit /etc/hopp.conf             # baud = 115200
sudo systemctl start hopp
```

### Setup 2: Local USB gadget (`backend = gadget`)

```
 keyboard + mouse ──► this board ──USB (device port)── other PC
```

hopp runs on a board that can act as a USB device itself, such as a
Raspberry Pi 4/5 (USB-C port) or Pi Zero 2 W (data port). Your keyboard and
mouse plug into the board, and the board's device port goes into the other PC.
`setup-gadget.sh` creates a keyboard on `/dev/hidg0` and a mouse on
`/dev/hidg1`.

```sh
# on a Raspberry Pi: add  dtoverlay=dwc2,dr_mode=peripheral  to /boot/firmware/config.txt, reboot
ls /sys/class/udc                        # must list a controller
sudoedit /etc/hopp.conf             # backend = gadget

# create the gadget before the daemon starts
sudo systemctl edit hopp            # add the two lines below
#   [Service]
#   ExecStartPre=/usr/lib/hopp/setup-gadget.sh

sudo hopp list
sudo systemctl enable --now hopp
```

To remove the gadget again: `sudo /usr/lib/hopp/setup-gadget.sh remove`.

### Setup 3: Network relay (`backend = net`)

```
 this PC ──network── Raspberry Pi (hopp relay) ──USB (device port)── other PC
```

The Pi runs `hopp relay`, which creates the USB gadget and forwards the
reports it receives from this PC. Build and copy it over:

```sh
make relay-arm64                         # static binary for 64-bit Raspberry Pi OS
scp hopp-arm64 dist/setup-gadget.sh dist/hopp-relay.service pi@raspberrypi.local:
```

On the Pi:

```sh
# add  dtoverlay=dwc2,dr_mode=peripheral  to /boot/firmware/config.txt, reboot
sudo install -m755 hopp-arm64 /usr/bin/hopp
sudo install -Dm755 setup-gadget.sh /usr/lib/hopp/setup-gadget.sh
echo 'token = <secret>' | sudo tee /etc/hopp.conf && sudo chmod 600 /etc/hopp.conf
sudo cp hopp-relay.service /etc/systemd/system/ && sudo systemctl enable --now hopp-relay
```

On this PC:

```sh
sudoedit /etc/hopp.conf             # backend = net, target = raspberrypi.local:7777, token = <secret>
sudo hopp list
sudo systemctl enable --now hopp
```

The token is a plain shared secret and the link is not encrypted, so use the
relay only on a trusted network.

## GNOME Shell extension

The extension is an optional front-end for the daemon. It does no input
grabbing or USB work itself: it talks to the daemon over the system D-Bus
(see [D-Bus interface](#d-bus-interface)). This is why the hotkey keeps working
when the shell is locked, frozen or restarting, or when the extension is off.

It is packaged separately as `gnome-shell-extension-hopp` and supports
GNOME Shell 45 to 51. To enable it:

```sh
gnome-extensions enable hopp@hopp.local   # log out and back in first on Wayland
```

What it does:

- **Top-bar icon.** A keyboard icon means this PC has control. A display icon in
  the accent colour means the other PC has control. The icon is dimmed when the
  daemon isn't running or the other PC isn't connected.
- **Toggle.** The menu has a "Control other PC" switch that does the same thing
  as the hotkey. If the switch fails, for example because the other PC can't be
  reached, an error notification appears and the switch flips back.
  The switch is hidden while the other PC isn't connected.
- **Status.** The current hotkey is shown next to the switch. A line below it
  appears only when something is wrong: the service isn't running, the other PC
  isn't connected, or no keyboard or mouse was found.
- **On-screen notification.** Every switch shows a GNOME OSD saying
  "Keyboard & mouse → other PC" or "Keyboard & mouse → this PC". This happens
  however the switch was made: with the hotkey, the toggle, `busctl`, or
  automatically when the link drops.
- **Monitors off (optional).** With `monitor-off = true`, this PC's monitors
  turn off while the other PC has control and come back on when control returns
  or the daemon stops. This also works on the lock screen. Handy when both PCs
  share a monitor that picks its input automatically.
- **Settings.** "Settings" in the menu (or `gnome-extensions prefs
  hopp@hopp.local`) opens a preferences window for
  `/etc/hopp.conf`:
  - backend and hotkey
  - whether to turn off the monitors while the other PC has control
  - the options for the selected backend: serial port and baud rate, gadget
    nodes, or relay address and token
  - which keyboards and mice to grab, either all of them or a chosen set. The
    list shows the connected devices by their stable `/dev/input/by-id` path.

  Changes are saved right away; there is no Apply button. Text fields are saved
  when you press Enter or the check mark in the row. The daemon checks each
  change, updates the config file (keeping its comments) and reloads without a
  restart. While it reloads, your devices are released and grabbed again, and
  control returns to this PC. If a value is rejected, the error appears in the
  window and the file stays as it was. `on-switch` can't be set here, because it
  runs a shell command as root. Edit the file for that one.

Anyone can see the status, but only members of `wheel` can use the toggle and
the settings (see [Permissions](#d-bus-interface)).

## Configuration

Settings live in `/etc/hopp.conf`, using the same names as the
command-line flags (`hopp run -h`). Flags override the file. You can edit
it by hand (then `sudo systemctl restart hopp`) or from the
[extension's settings](#gnome-shell-extension), which apply right away.

| key | default | |
|-----|---------|-|
| `backend` | `ch9329` | `ch9329`, `gadget` or `net` |
| `hotkey` | `ctrl+alt+k` | Keys joined with `+`. `ctrl`, `alt`, `shift` and `super` match either side. You can also name one side (`rightctrl`) or any evdev key (`scrolllock`, `pause`, `f13`). |
| `serial`, `baud` | `/dev/ttyUSB0`, `9600` | ch9329 |
| `hidg-kbd`, `hidg-mouse` | `/dev/hidg0`, `/dev/hidg1` | gadget, and the relay |
| `target`, `token` | | net: the relay's `host:port` and its shared secret |
| `listen` | `:7777` | relay |
| `device` | autodetect | Grab only these devices (repeatable). Without it, hotplugged devices are picked up automatically. |
| `monitor-off` | `false` | `true` turns this PC's monitors off while the other PC has control. Needs the [GNOME extension](#gnome-shell-extension). |
| `on-switch` | | Shell command run as root after every switch, with `$HOPP_MODE` set to `local` or `remote` |

## Behaviour

- **No stuck keys.** When you switch, everything held on the side you leave is
  released. Keys you're still holding, such as the hotkey's modifiers, are
  ignored on the new side until you let go of them. The key that completes the
  hotkey is never passed on to either PC.
- **Startup.** A device is grabbed only once none of its keys are pressed, so
  the Enter that started the daemon doesn't get stuck.
- **Link loss.** If the cable or relay goes away while you're in remote mode,
  control returns to this PC automatically. If the other PC can't be reached
  when you press the hotkey, you stay local.
- **Crash safety.** If the daemon dies, the kernel drops the grab and your
  devices work normally again.
- **LEDs.** Caps Lock and Num Lock LEDs follow this PC's state.
- **Mouse.** Motion is merged while the link is busy, so the pointer never lags
  behind. The gadget and relay mouse uses 16-bit deltas.

## Limitations

- Keyboard reports use 6-key rollover (boot protocol).
- Media keys that come from separate "Consumer Control" devices aren't
  grabbed, so they always act on this PC.
- Touchpads (absolute multitouch) aren't forwarded yet. Mice and keyboards are.

## D-Bus interface

The daemon registers `org.hopp.Daemon` with the object
`/org/hopp/Daemon` and the interface `org.hopp.Daemon1`:

```sh
busctl get-property org.hopp.Daemon /org/hopp/Daemon org.hopp.Daemon1 Mode
busctl call org.hopp.Daemon /org/hopp/Daemon org.hopp.Daemon1 Toggle
busctl call org.hopp.Daemon /org/hopp/Daemon org.hopp.Daemon1 SetMode s remote
```

- **Methods:**
  - `Toggle()` and `SetMode(s mode)` switch control. `mode` is `local` or `remote`.
  - `GetConfig() → a{sas}` returns the current settings.
  - `SetConfig(a{sas} values)` validates the given keys, saves them to the
    config file and reloads. An empty list resets a key to its default. Only
    `backend`, `hotkey`, `serial`, `baud`, `hidg-kbd`, `hidg-mouse`, `target`,
    `token`, `device` and `monitor-off` are accepted. Device paths must point to a matching
    device node: `/dev/tty*`, `/dev/hidgN` or `/dev/input/event*`.
  - `ListInputDevices() → a(sssb)` lists input devices as path, name, kind
    (`kbd`, `mouse`, `kbd+mouse` or `-`), and whether they're grabbed by
    default.
- **Properties:** `Mode` (s), `Connected` (b), `Backend` (s), `Hotkey` (s), `Devices` (as), `MonitorOff` (b), with change signals.
- **Permissions:** anyone can read the properties. Only members of `wheel` can
  call the methods, which means switching and reading or changing the settings.
  To use a different group, edit
  `/usr/share/dbus-1/system.d/org.hopp.Daemon.conf`.

```sh
busctl call org.hopp.Daemon /org/hopp/Daemon org.hopp.Daemon1 \
    SetConfig 'a{sas}' 1 hotkey 1 scrolllock
```

## Development

```sh
make build test
sudo go test ./internal/evdev            # kernel integration test (virtual devices only)
HOPP_BUS=session ./hopp run --config /dev/null ...   # D-Bus on the session bus
```

Layout:

- `cmd/hopp`: the CLI
- `internal/switcher`: grabbing, hotkey and switching
- `internal/evdev`: raw evdev and uinput ioctls
- `internal/sink`: the backends
- `internal/relay`: the Raspberry Pi relay
- `internal/config`: config file parsing, validation and rewriting
- `internal/dbusapi`: the D-Bus interface
- `gnome-extension/`: the GNOME Shell extension
- `dist/`: config, systemd units, D-Bus policy and the gadget setup script
- `packaging/arch/`: the PKGBUILD
