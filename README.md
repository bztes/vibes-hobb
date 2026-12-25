# Hopp

A software KVM switch for Linux. Press **Ctrl+Alt+K** and your keyboard and
mouse control a second PC, which sees them as ordinary USB devices. Press it
again and control comes back. The other PC needs no software.

Hopp is a systemd service, so the hotkey also works on the lock screen and in a
TTY. An optional GNOME Shell extension (45–51) adds a top-bar indicator, a
toggle and a settings window.

## What you need

A normal PC can't act as a USB keyboard, so you need one of these:

| `backend` | hardware |
|-----------|----------|
| `ch9329` (easiest) | A "CH9329 + CH340" USB-to-HID cable between the two PCs |
| `net` | A Raspberry Pi 4/5 or Zero 2 W plugged into the other PC, reachable over the network |
| `gadget` | Hopp runs on the Pi itself, with your keyboard and mouse plugged into it |

## Install

These steps use the `ch9329` cable. For a Raspberry Pi, do steps 1 and 2, then
go to [Raspberry Pi setups](#raspberry-pi-setups).

**1. Get the code**

```sh
git clone https://github.com/bztes/vibes-hobb.git
cd vibes-hobb
```

**2. Build and install**

On Arch Linux, with `base-devel` installed:

```sh
cd packaging/arch
makepkg -si
```

**3. Connect the cable**

Plug the CH340 end into this PC and the CH9329 end into the other PC, then find
its name:

```sh
ls /dev/serial/by-id/
```

**4. Configure**

Run `sudoedit /etc/hopp.conf` and set:

```ini
backend = ch9329
serial = /dev/serial/by-id/<name from step 3>
```

**5. Start**

```sh
sudo hopp list                       # * marks the devices Hopp will grab
sudo systemctl enable --now hopp
```

Press **Ctrl+Alt+K** to switch. If nothing happens, check `journalctl -u hopp`.

**6. GNOME extension (optional)**

Log out and back in, then:

```sh
gnome-extensions enable hopp@hopp.local
```

Anyone logged in at this PC can use the toggle. The settings window asks for an
admin password.

### Faster mouse (recommended)

The cable ships at 9600 baud, about 85 mouse updates per second. Switch it to
115200 once:

```sh
sudo systemctl stop hopp
sudo hopp ch9329-baud --serial /dev/serial/by-id/<name> --baud 9600 --new-baud 115200
sudoedit /etc/hopp.conf              # baud = 115200
sudo systemctl start hopp
```

## Raspberry Pi setups

For both, add `dtoverlay=dwc2,dr_mode=peripheral` to `/boot/firmware/config.txt`
on the Pi and reboot. Connect the Pi's USB-C port (Zero 2 W: data port) to the
other PC.

### Network relay (`net`)

On this PC, in the cloned folder (needs Go):

```sh
make relay-arm64                     # for 64-bit Raspberry Pi OS
scp hopp-arm64 dist/setup-gadget.sh dist/hopp-relay.service pi@raspberrypi.local:
```

On the Pi:

```sh
sudo install -m755 hopp-arm64 /usr/bin/hopp
sudo install -Dm755 setup-gadget.sh /usr/lib/hopp/setup-gadget.sh
sudo install -m644 hopp-relay.service /etc/systemd/system/
echo 'token = <secret>' | sudo tee /etc/hopp.conf
sudo chmod 600 /etc/hopp.conf
sudo systemctl enable --now hopp-relay
```

On this PC, set the following in `/etc/hopp.conf`, then continue with step 5:

```ini
backend = net
target = raspberrypi.local:7777
token = <secret>
```

The connection is not encrypted. Use it only on a trusted network.

### Hopp on the Pi (`gadget`)

With Hopp installed on the Pi (Arch Linux ARM, 64-bit), set `backend = gadget` in `/etc/hopp.conf`. Then
run `sudo systemctl edit hopp` and add the following, so the USB gadget is
created before Hopp starts:

```ini
[Service]
ExecStartPre=+/usr/lib/hopp/setup-gadget.sh
```

Continue with step 5.

## Configuration

Settings live in `/etc/hopp.conf`. Run `sudo systemctl restart hopp` after
editing, or use the extension's settings window, which applies changes right
away.

| key | default | |
|-----|---------|-|
| `backend` | `ch9329` | `ch9329`, `net` or `gadget` |
| `hotkey` | `ctrl+alt+k` | Keys joined with `+`, e.g. `rightctrl+f13` or `scrolllock` |
| `serial`, `baud` | `/dev/ttyUSB0`, `9600` | `ch9329` only |
| `target`, `token` | | `net` only: relay `host:port` and shared secret |
| `listen` | `:7777` | Relay only: address to listen on |
| `hidg-kbd`, `hidg-mouse` | `/dev/hidg0`, `/dev/hidg1` | `gadget` and relay |
| `device` | all | Grab only this device (repeatable) |
| `monitor-off` | `false` | Turn this PC's monitors off while the other PC has control (needs the extension) |
| `monitor-input` | | Switch monitors to this input while the other PC has control, see [below](#switch-the-monitor-input) |
| `on-switch` | | Command run as root after each switch; `$HOPP_MODE` is `local` or `remote` |

### Switch the monitor input

If a monitor is connected to both PCs, Hopp can switch it along with the
keyboard and mouse. Set `monitor-input` to the input the *other* PC is plugged
into:

```ini
monitor-input = hdmi1
```

Inputs are `hdmi1`, `hdmi2`, `dp1`, `dp2`, `usbc`, `dvi1`, `dvi2`, `vga1`,
`vga2`, or a number if your monitor uses its own. This applies to all external
monitors; to choose per monitor, use `DP-1:hdmi1, HDMI-A-1:dp2`. When control
returns, each monitor goes back to the input it had before.

`sudo hopp monitors` lists the connectors and their current inputs. To find an
input's value, select that input on the monitor and run it again. If it reports
that `i2c-dev` is not loaded, run `sudo modprobe i2c-dev`; the service does this
itself.

The monitor must support DDC/CI, which often has to be enabled in its menu. Some
monitors only listen to the PC they are showing and can't be switched back this
way; use the monitor's own button for those. Leave `monitor-off` disabled for
monitors you switch.

## Good to know

- If the cable or relay disconnects, control returns to this PC.
- Touchpads and separate media-key devices aren't forwarded.
- At most 6 regular keys can be held at once on the other PC.
- To switch from a script:
  `busctl call org.hopp.Daemon /org/hopp/Daemon org.hopp.Daemon1 Toggle`

## Development

```sh
make build test
sudo go test ./internal/evdev        # kernel integration test, virtual devices only
```
