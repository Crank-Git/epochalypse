package service

import (
	"fmt"
	"net"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// sourceConn answers each datagram from the address that received it.
// On a wildcard socket the kernel otherwise selects the source, and resolvers reject a reply from another address.
type sourceConn struct {
	*net.UDPConn
	control []byte
}

// datagramPeer carries the reply source with the peer address.
type datagramPeer struct {
	*net.UDPAddr
	source []byte
}

func newSourceConn(conn *net.UDPConn) (*sourceConn, error) {
	// A dual-stack socket needs both options. A single-family socket rejects the other one.
	err6 := ipv6.NewPacketConn(conn).SetControlMessage(ipv6.FlagDst, true)
	err4 := ipv4.NewPacketConn(conn).SetControlMessage(ipv4.FlagDst, true)
	if err6 != nil && err4 != nil {
		return nil, fmt.Errorf("read UDP destination addresses: %w", err4)
	}
	return &sourceConn{UDPConn: conn, control: make([]byte, 256)}, nil
}

// ReadFrom has one caller at a time, because serveUDP owns the control buffer.
func (c *sourceConn) ReadFrom(data []byte) (int, net.Addr, error) {
	n, size, _, peer, err := c.ReadMsgUDP(data, c.control)
	if err != nil {
		return n, nil, err
	}
	return n, &datagramPeer{UDPAddr: peer, source: replySource(c.control[:size])}, nil
}

func (c *sourceConn) WriteTo(data []byte, peer net.Addr) (int, error) {
	datagram, ok := peer.(*datagramPeer)
	if !ok {
		return c.UDPConn.WriteTo(data, peer)
	}
	n, _, err := c.WriteMsgUDP(data, datagram.source, datagram.UDPAddr)
	return n, err
}

// replySource returns no control data for an unknown destination, and the kernel then selects the source.
func replySource(control []byte) []byte {
	var destination net.IP
	var six ipv6.ControlMessage
	var four ipv4.ControlMessage
	if six.Parse(control) == nil && six.Dst != nil {
		destination = six.Dst
	} else if four.Parse(control) == nil && four.Dst != nil {
		destination = four.Dst
	}
	if destination == nil {
		return nil
	}
	if destination.To4() == nil {
		return (&ipv6.ControlMessage{Src: destination}).Marshal()
	}
	return (&ipv4.ControlMessage{Src: destination}).Marshal()
}
