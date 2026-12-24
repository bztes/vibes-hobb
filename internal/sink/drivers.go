package sink

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// ---------------------------------------------------------------- gadget --

// Gadget writes to configfs HID gadget nodes (this machine is the USB device).
type Gadget struct {
	KbdPath, MousePath string
	kbd, mouse         *os.File
}

func (g *Gadget) Name() string    { return "gadget" }
func (g *Gadget) MouseLimit() int { return 32767 }

func (g *Gadget) Open() error {
	k, err := os.OpenFile(g.KbdPath, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	m, err := os.OpenFile(g.MousePath, os.O_WRONLY, 0)
	if err != nil {
		k.Close()
		return err
	}
	g.kbd, g.mouse = k, m
	return nil
}

func (g *Gadget) Close() error {
	for _, f := range []*os.File{g.kbd, g.mouse} {
		if f != nil {
			f.Close()
		}
	}
	g.kbd, g.mouse = nil, nil
	return nil
}

func (g *Gadget) WriteKbd(r [8]byte) error { _, err := g.kbd.Write(r[:]); return err }

func (g *Gadget) WriteMouse(b byte, dx, dy, w, h int) error {
	_, err := g.mouse.Write(GadgetMouseReport(b, dx, dy, w, h))
	return err
}

// ---------------------------------------------------------------- ch9329 --

const (
	ch9329Kbd      = 0x02
	ch9329MouseRel = 0x05
	ch9329GetCfg   = 0x08
	ch9329SetCfg   = 0x09
	ch9329Reset    = 0x0F
)

// CH9329Frame builds a command frame: 57 AB addr cmd len data... checksum.
func CH9329Frame(cmd byte, data []byte) []byte {
	f := append([]byte{0x57, 0xAB, 0x00, cmd, byte(len(data))}, data...)
	var sum byte
	for _, b := range f {
		sum += b
	}
	return append(f, sum)
}

var bauds = map[int]uint32{
	9600: unix.B9600, 19200: unix.B19200, 38400: unix.B38400,
	57600: unix.B57600, 115200: unix.B115200,
}

func openSerial(path string, baud int) (int, error) {
	speed, ok := bauds[baud]
	if !ok {
		return -1, fmt.Errorf("unsupported baud rate %d", baud)
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("%s: %w", path, err)
	}
	t := &unix.Termios{
		Cflag:  unix.CS8 | unix.CREAD | unix.CLOCAL | speed,
		Ispeed: speed,
		Ospeed: speed,
	}
	t.Cc[unix.VMIN] = 0 // non-blocking reads
	t.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, t); err != nil {
		unix.Close(fd)
		return -1, err
	}
	_ = unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIOFLUSH)
	return fd, nil
}

func tcdrain(fd int) error { return unix.IoctlSetInt(fd, unix.TCSBRK, 1) }

// CH9329 drives a WCH CH9329 UART-to-USB-HID chip ("USB HID KVM cable").
type CH9329 struct {
	Path string
	Baud int
	fd   int
}

func (c *CH9329) Name() string    { return "ch9329" }
func (c *CH9329) MouseLimit() int { return 127 }

func (c *CH9329) Open() error {
	fd, err := openSerial(c.Path, c.Baud)
	if err != nil {
		return err
	}
	c.fd = fd
	return nil
}

func (c *CH9329) Close() error { return unix.Close(c.fd) }

func (c *CH9329) send(frame []byte) error {
	if _, err := unix.Write(c.fd, frame); err != nil {
		return err
	}
	// Wait until it is on the wire, so the queue (and motion merging) lives
	// in the Link instead of the kernel's tty buffer.
	if err := tcdrain(c.fd); err != nil {
		return err
	}
	buf := make([]byte, 256)
	_, _ = unix.Read(c.fd, buf) // discard the chip's ACK frames
	return nil
}

func (c *CH9329) WriteKbd(r [8]byte) error { return c.send(CH9329Frame(ch9329Kbd, r[:])) }

func (c *CH9329) WriteMouse(b byte, dx, dy, w, _ int) error {
	return c.send(CH9329Frame(ch9329MouseRel, []byte{0x01, b & 0x1F, byte(int8(dx)), byte(int8(dy)), byte(int8(w))}))
}

// CH9329SetBaud read-modify-writes the chip config to change its UART baud.
func CH9329SetBaud(path string, baud, newBaud int) error {
	if _, ok := bauds[newBaud]; !ok {
		return fmt.Errorf("unsupported baud rate %d", newBaud)
	}
	fd, err := openSerial(path, baud)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	xfer := func(frame []byte) []byte {
		unix.Write(fd, frame)
		tcdrain(fd)
		time.Sleep(200 * time.Millisecond)
		buf := make([]byte, 128)
		n, _ := unix.Read(fd, buf)
		return buf[:max(n, 0)]
	}
	resp := xfer(CH9329Frame(ch9329GetCfg, nil))
	i := bytes.Index(resp, []byte{0x57, 0xAB})
	if i < 0 || len(resp) < i+6 || resp[i+3] != ch9329GetCfg|0x80 || len(resp) < i+5+int(resp[i+4]) {
		return fmt.Errorf("no valid config reply at %d baud (got % x)", baud, resp)
	}
	cfg := append([]byte(nil), resp[i+5:i+5+int(resp[i+4])]...)
	if len(cfg) < 7 {
		return fmt.Errorf("config reply too short (% x)", resp)
	}
	binary.BigEndian.PutUint32(cfg[3:7], uint32(newBaud))
	xfer(CH9329Frame(ch9329SetCfg, cfg))
	xfer(CH9329Frame(ch9329Reset, nil))
	return nil
}

// ------------------------------------------------------------------- net --

// NetMagic starts the relay handshake: magic, token length, token.
var NetMagic = []byte("HIDSW1")

// Net sends reports to `hopp relay` over TCP.
type Net struct {
	Addr, Token string
	conn        net.Conn
}

func (n *Net) Name() string    { return "net" }
func (n *Net) MouseLimit() int { return 32767 }

func (n *Net) Open() error {
	c, err := net.DialTimeout("tcp", n.Addr, 3*time.Second)
	if err != nil {
		return err
	}
	if len(n.Token) > 255 {
		c.Close()
		return errors.New("token too long")
	}
	hello := append(append([]byte(nil), NetMagic...), byte(len(n.Token)))
	hello = append(hello, n.Token...)
	c.SetDeadline(time.Now().Add(5 * time.Second))
	ok := make([]byte, 2)
	if _, err := c.Write(hello); err != nil {
		c.Close()
		return err
	}
	if _, err := io.ReadFull(c, ok); err != nil || string(ok) != "OK" {
		c.Close()
		return errors.New("relay rejected the token")
	}
	c.SetDeadline(time.Time{})
	n.conn = c
	return nil
}

func (n *Net) Close() error { return n.conn.Close() }

func (n *Net) write(b []byte) error {
	n.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	_, err := n.conn.Write(b)
	return err
}

func (n *Net) WriteKbd(r [8]byte) error { return n.write(append([]byte{'K'}, r[:]...)) }

func (n *Net) WriteMouse(b byte, dx, dy, w, h int) error {
	return n.write(append([]byte{'M'}, GadgetMouseReport(b, dx, dy, w, h)...))
}
