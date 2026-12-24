// Package relay runs on a USB-gadget-capable board (Raspberry Pi 4/5 via
// USB-C, Pi Zero 2 W) plugged into the target PC. It receives reports from
// `hopp run` with backend=net and writes them to /dev/hidg*.
package relay

import (
	"bytes"
	"crypto/subtle"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/bztes/vibes-hopp/internal/sink"
)

func Serve(listen, token, kbdPath, mousePath string) error {
	kbd, err := os.OpenFile(kbdPath, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	mouse, err := os.OpenFile(mousePath, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	slog.Info("relay listening", "addr", listen)
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		handle(c, token, kbd, mouse) // one client at a time
	}
}

func handle(c net.Conn, token string, kbd, mouse *os.File) {
	addr := c.RemoteAddr().String()
	defer func() {
		c.Close()
		// Never leave keys or buttons stuck on the target.
		kbd.Write(make([]byte, 8))
		mouse.Write(sink.GadgetMouseReport(0, 0, 0, 0, 0))
	}()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	hdr := make([]byte, len(sink.NetMagic)+1)
	if _, err := io.ReadFull(c, hdr); err != nil {
		return
	}
	got := make([]byte, hdr[len(hdr)-1])
	if _, err := io.ReadFull(c, got); err != nil {
		return
	}
	if !bytes.Equal(hdr[:len(sink.NetMagic)], sink.NetMagic) || subtle.ConstantTimeCompare(got, []byte(token)) != 1 {
		slog.Warn("rejected client (bad handshake/token)", "client", addr)
		return
	}
	c.Write([]byte("OK"))
	c.SetDeadline(time.Time{})
	slog.Info("client connected", "client", addr)
	buf := make([]byte, 8)
	for {
		if _, err := io.ReadFull(c, buf[:1]); err != nil {
			slog.Info("client gone", "client", addr, "err", err)
			return
		}
		var n int
		var dst *os.File
		switch buf[0] {
		case 'K':
			n, dst = 8, kbd
		case 'M':
			n, dst = 7, mouse
		default:
			slog.Warn("bad frame", "client", addr, "type", fmt.Sprintf("%q", buf[0]))
			return
		}
		if _, err := io.ReadFull(c, buf[:n]); err != nil {
			return
		}
		if _, err := dst.Write(buf[:n]); err != nil {
			slog.Error("hidg write failed", "err", err)
			return
		}
	}
}
