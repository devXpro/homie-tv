package wol

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"
)

func TestPacket(t *testing.T) {
	p, err := Packet("20:3d:bd:38:e1:c8")
	if err != nil {
		t.Fatal(err)
	}
	mac := []byte{0x20, 0x3d, 0xbd, 0x38, 0xe1, 0xc8}
	want := append(bytes.Repeat([]byte{0xff}, 6), bytes.Repeat(mac, 16)...)
	if !bytes.Equal(p, want) {
		t.Errorf("Packet() = % x\nwant % x", p, want)
	}
}

func TestPacketBadMAC(t *testing.T) {
	for _, mac := range []string{"", "nope", "00:00:5e:10:00:00:00:01"} {
		if _, err := Packet(mac); err == nil {
			t.Errorf("Packet(%q) returned no error", mac)
		}
	}
}

func TestSend(t *testing.T) {
	ln, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	const mac = "20:3d:bd:38:e1:c8"
	if err := Send(context.Background(), mac, ln.LocalAddr().String()); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 256)
	if err := ln.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	n, _, err := ln.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := Packet(mac)
	if !bytes.Equal(buf[:n], want) {
		t.Errorf("received % x\nwant % x", buf[:n], want)
	}
}
