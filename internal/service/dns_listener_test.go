package service

import (
	"errors"
	"net"
	"syscall"
	"testing"
)

var dnsTestQuery = []byte{0x12, 0x34, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0}

// scriptedPackets returns each scripted read result before the closed socket error.
type scriptedPackets struct {
	net.PacketConn
	reads    []error
	writeErr error
	writes   int
}

func (c *scriptedPackets) ReadFrom(buffer []byte) (int, net.Addr, error) {
	if len(c.reads) == 0 {
		return 0, nil, net.ErrClosed
	}
	err := c.reads[0]
	c.reads = c.reads[1:]
	if err != nil {
		return 0, nil, err
	}
	return copy(buffer, dnsTestQuery), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, nil
}

func (c *scriptedPackets) WriteTo(response []byte, _ net.Addr) (int, error) {
	c.writes++
	return len(response), c.writeErr
}

func TestUDPServesTheNextQueryAfterAReplyFails(t *testing.T) {
	packets := &scriptedPackets{reads: []error{nil, nil}, writeErr: syscall.EINVAL}
	d := dnsListeners{udp: packets}
	if err := d.serveUDP(); !errors.Is(err, net.ErrClosed) || packets.writes != 2 {
		t.Fatalf("listener stops after a failed reply: writes=%d error=%v", packets.writes, err)
	}
}

func TestUDPServesTheNextQueryAfterAReadFails(t *testing.T) {
	packets := &scriptedPackets{reads: []error{syscall.ENOBUFS, nil}}
	d := dnsListeners{udp: packets}
	if err := d.serveUDP(); !errors.Is(err, net.ErrClosed) || packets.writes != 1 {
		t.Fatalf("listener stops after a failed read: writes=%d error=%v", packets.writes, err)
	}
}

// scriptedAccepts returns each scripted accept result before the closed listener error.
type scriptedAccepts struct {
	net.Listener
	accepts []error
	served  int
}

func (l *scriptedAccepts) Accept() (net.Conn, error) {
	if len(l.accepts) == 0 {
		return nil, net.ErrClosed
	}
	err := l.accepts[0]
	l.accepts = l.accepts[1:]
	if err != nil {
		return nil, err
	}
	l.served++
	client, server := net.Pipe()
	_ = client.Close()
	return server, nil
}

func TestTCPAcceptsTheNextConnectionAfterAnAcceptFails(t *testing.T) {
	listener := &scriptedAccepts{accepts: []error{syscall.EMFILE, syscall.EMFILE, nil}}
	d := dnsListeners{tcp: listener}
	if err := d.serveTCP(); !errors.Is(err, net.ErrClosed) || listener.served != 1 {
		t.Fatalf("listener stops after a failed accept: served=%d error=%v", listener.served, err)
	}
}

func TestListenerRetryDelayHasABound(t *testing.T) {
	delay := nextListenerDelay(0)
	if delay <= 0 {
		t.Fatal("a persistent listener error causes a busy loop")
	}
	for range 20 {
		delay = nextListenerDelay(delay)
	}
	if delay != maxListenerDelay {
		t.Fatalf("retry delay: %s", delay)
	}
}
