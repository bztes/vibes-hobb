package relay

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bztes/vibes-hopp/internal/sink"
)

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	kp, mp := filepath.Join(dir, "k"), filepath.Join(dir, "m")
	os.WriteFile(kp, nil, 0o600)
	os.WriteFile(mp, nil, 0o600)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	go Serve(addr, "sekrit", kp, mp)
	time.Sleep(100 * time.Millisecond)

	bad := &sink.Net{Addr: addr, Token: "wrong"}
	if err := bad.Open(); err == nil {
		t.Fatal("wrong token accepted")
	}
	time.Sleep(50 * time.Millisecond) // its disconnect writes one release-all

	l := sink.New(&sink.Net{Addr: addr, Token: "sekrit"})
	if err := l.EnsureOpen(); err != nil {
		t.Fatal(err)
	}
	l.Keyboard([8]byte{0x02, 0, 0x04})
	l.Mouse(1, 40000, -5, 1, 0)
	time.Sleep(100 * time.Millisecond)
	l.Close()
	time.Sleep(100 * time.Millisecond)

	k, _ := os.ReadFile(kp)
	m, _ := os.ReadFile(mp)
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	release := make([]byte, 8) // relay releases all keys on every disconnect
	wantK := cat(release, []byte{0x02, 0, 0x04, 0, 0, 0, 0, 0}, release)
	if !bytes.Equal(k, wantK) {
		t.Errorf("kbd % x", k)
	}
	mrel := sink.GadgetMouseReport(0, 0, 0, 0, 0)
	wantM := cat(mrel, sink.GadgetMouseReport(1, 32767, -5, 1, 0), sink.GadgetMouseReport(1, 7233, 0, 0, 0), mrel)
	if !bytes.Equal(m, wantM) {
		t.Errorf("mouse % x\nwant  % x", m, wantM)
	}
}
