#!/bin/bash
# Create a USB HID gadget (keyboard on /dev/hidg0, mouse on /dev/hidg1) via
# configfs. Run as root on a board with a USB device controller (UDC), e.g. a
# Raspberry Pi 4/5 (USB-C port) or Pi Zero 2 W (data port), with
# `dtoverlay=dwc2,dr_mode=peripheral` in /boot/firmware/config.txt.
#
#   sudo ./setup-gadget.sh          # create + bind
#   sudo ./setup-gadget.sh remove   # unbind + remove
set -eu

G=/sys/kernel/config/usb_gadget/hopp

if [ "${1:-}" = "remove" ]; then
    [ -d "$G" ] || exit 0
    echo "" > "$G/UDC" 2>/dev/null || true
    rm -f "$G"/configs/c.1/hid.*
    rmdir "$G"/configs/c.1/strings/0x409 "$G"/configs/c.1 \
          "$G"/functions/hid.* "$G"/strings/0x409 "$G"
    exit 0
fi

modprobe libcomposite
mountpoint -q /sys/kernel/config || mount -t configfs none /sys/kernel/config
[ -d "$G" ] && { echo "gadget already exists ($G)"; exit 0; }

mkdir -p "$G"
cd "$G"
echo 0x1d6b > idVendor        # Linux Foundation
echo 0x0104 > idProduct       # Multifunction Composite Gadget
echo 0x0100 > bcdDevice
echo 0x0200 > bcdUSB
mkdir -p strings/0x409
echo "hopp"       > strings/0x409/manufacturer
echo "hopp KVM"   > strings/0x409/product
echo "0001"            > strings/0x409/serialnumber

# Keyboard: boot protocol, 8-byte report (mods, reserved, 6 keys), LED output.
mkdir -p functions/hid.kbd
echo 1 > functions/hid.kbd/protocol
echo 1 > functions/hid.kbd/subclass
echo 8 > functions/hid.kbd/report_length
printf '\x05\x01\x09\x06\xa1\x01\x05\x07\x19\xe0\x29\xe7\x15\x00\x25\x01\x75\x01\x95\x08\x81\x02\x95\x01\x75\x08\x81\x03\x95\x05\x75\x01\x05\x08\x19\x01\x29\x05\x91\x02\x95\x01\x75\x03\x91\x03\x95\x06\x75\x08\x15\x00\x26\xff\x00\x05\x07\x19\x00\x2a\xff\x00\x81\x00\xc0' \
    > functions/hid.kbd/report_desc

# Mouse: 5 buttons, 16-bit relative X/Y, wheel, horizontal wheel (AC Pan).
# Report: buttons(1) x(2) y(2) wheel(1) pan(1) = 7 bytes.
mkdir -p functions/hid.mouse
echo 0 > functions/hid.mouse/protocol
echo 0 > functions/hid.mouse/subclass
echo 7 > functions/hid.mouse/report_length
printf '\x05\x01\x09\x02\xa1\x01\x09\x01\xa1\x00\x05\x09\x19\x01\x29\x05\x15\x00\x25\x01\x95\x05\x75\x01\x81\x02\x95\x01\x75\x03\x81\x01\x05\x01\x09\x30\x09\x31\x16\x01\x80\x26\xff\x7f\x75\x10\x95\x02\x81\x06\x09\x38\x15\x81\x25\x7f\x75\x08\x95\x01\x81\x06\x05\x0c\x0a\x38\x02\x15\x81\x25\x7f\x75\x08\x95\x01\x81\x06\xc0\xc0' \
    > functions/hid.mouse/report_desc

mkdir -p configs/c.1/strings/0x409
echo "keyboard+mouse" > configs/c.1/strings/0x409/configuration
echo 100 > configs/c.1/MaxPower
ln -s functions/hid.kbd   configs/c.1/
ln -s functions/hid.mouse configs/c.1/

UDC=$(ls /sys/class/udc | head -n1)
[ -n "$UDC" ] || { echo "no USB device controller found (is dwc2 loaded?)" >&2; exit 1; }
echo "$UDC" > UDC
echo "gadget bound to $UDC: keyboard=/dev/hidg0 mouse=/dev/hidg1"
