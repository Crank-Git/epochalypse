package service

import (
	"context"
	"net"
	"testing"
	"time"
)

func checkUDPReply(t *testing.T, bind, target string) {
	t.Helper()
	d, err := openDNS(context.Background(), bind)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = d.serveUDP(); close(done) }()
	defer func() { d.close(); <-done }()
	_, port, err := net.SplitHostPort(d.udp.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	// A connected socket discards a reply from any address except the one it queries.
	var dialer net.Dialer
	conn, err := dialer.DialContext(context.Background(), "udp", net.JoinHostPort(target, port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	for range 2 {
		if _, err := conn.Write([]byte{0x12, 0x34, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 1}); err != nil {
			t.Fatal(err)
		}
		var response [512]byte
		if n, err := conn.Read(response[:]); err != nil || n != 12 {
			t.Fatalf("bind %s target %s: %d bytes, %v", bind, target, n, err)
		}
	}
}

func TestUDPAnswersOnWildcardAndExplicitAddresses(t *testing.T) {
	for _, bind := range []string{"0.0.0.0:0", "[::]:0", "127.0.0.1:0"} {
		checkUDPReply(t, bind, "127.0.0.1")
	}
	checkUDPReply(t, "[::]:0", "::1")
	checkUDPReply(t, "[::1]:0", "::1")
}
