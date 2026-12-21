package app

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync/atomic"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/tun"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
)

// A single socket keeps a specific listen IP and avoids privileged interfaces.
type wgBind struct {
	ip   net.IP
	sock atomic.Pointer[net.UDPConn]
}

func (b *wgBind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	network := "udp6"
	if b.ip.To4() != nil {
		network = "udp4"
	}
	c, e := net.ListenUDP(network, &net.UDPAddr{IP: b.ip, Port: int(port)})
	if e != nil {
		return nil, 0, e
	}
	b.sock.Store(c)
	recv := func(buf [][]byte, size []int, eps []conn.Endpoint) (int, error) {
		n, a, e := c.ReadFromUDPAddrPort(buf[0])
		if e != nil {
			return 0, e
		}
		if n >= 4 {
			clear(buf[0][1:4])
		}
		size[0] = n
		eps[0] = &conn.StdNetEndpoint{AddrPort: a}
		return 1, nil
	}
	return []conn.ReceiveFunc{recv}, uint16(c.LocalAddr().(*net.UDPAddr).Port), nil
}

func (b *wgBind) Send(buf [][]byte, ep conn.Endpoint) error {
	c := b.sock.Load()
	if c == nil {
		return net.ErrClosed
	}
	for _, v := range buf {
		if _, e := c.WriteToUDPAddrPort(v, ep.(*conn.StdNetEndpoint).AddrPort); e != nil {
			return e
		}
	}
	return nil
}

func (b *wgBind) Close() error {
	if c := b.sock.Swap(nil); c != nil {
		return c.Close()
	}
	return nil
}

func (*wgBind) SetMark(uint32) error { return nil }
func (*wgBind) BatchSize() int       { return 1 }
func (*wgBind) ParseEndpoint(s string) (conn.Endpoint, error) {
	a, e := netip.ParseAddrPort(s)
	return &conn.StdNetEndpoint{AddrPort: a}, e
}

type wgTun struct {
	ctx    context.Context
	cancel context.CancelFunc
	ep     *channel.Endpoint
	events chan tun.Event
	mtu    int
}

func (t *wgTun) Name() (string, error)    { return "unifiedproxy", nil }
func (t *wgTun) File() *os.File           { return nil }
func (t *wgTun) MTU() (int, error)        { return t.mtu, nil }
func (t *wgTun) BatchSize() int           { return 1 }
func (t *wgTun) Events() <-chan tun.Event { return t.events }
func (t *wgTun) Close() error             { t.cancel(); close(t.events); return nil }
func (t *wgTun) Read(buf [][]byte, size []int, offset int) (int, error) {
	pkt := t.ep.ReadContext(t.ctx)
	if pkt == nil {
		return 0, os.ErrClosed
	}
	v := pkt.ToView()
	pkt.DecRef()
	size[0] = copy(buf[0][offset:], v.AsSlice())
	v.Release()
	return 1, nil
}

func (t *wgTun) Write(buf [][]byte, offset int) (int, error) {
	for _, v := range buf {
		if len(v) <= offset {
			continue
		}
		var proto tcpip.NetworkProtocolNumber
		switch v[offset] >> 4 {
		case 4:
			proto = ipv4.ProtocolNumber
		case 6:
			proto = ipv6.ProtocolNumber
		default:
			continue
		}
		// wireguard-go recycles its receive buffer as soon as Write returns.
		pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(append([]byte(nil), v[offset:]...))})
		t.ep.InjectInbound(proto, pkt)
		pkt.DecRef()
	}
	return len(buf), nil
}

func (g *wgGateway) newTun() (*wgTun, error) {
	w := g.in.WireGuard
	s := stack.New(stack.Options{NetworkProtocols: []stack.NetworkProtocolFactory{ipv4.NewProtocol, ipv6.NewProtocol}, TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol, icmp.NewProtocol4, icmp.NewProtocol6}})
	g.stack = s
	ctx, cancel := context.WithCancel(context.Background())
	t := &wgTun{ctx: ctx, cancel: cancel, ep: channel.New(256, uint32(w.MTU), ""), events: make(chan tun.Event), mtu: w.MTU}
	fail := func(e tcpip.Error) (*wgTun, error) {
		t.Close()
		s.Destroy()
		return nil, fmt.Errorf("WireGuard stack: %v", e)
	}
	if e := s.CreateNIC(1, t.ep); e != nil {
		return fail(e)
	}
	if e := s.SetPromiscuousMode(1, true); e != nil {
		return fail(e)
	}
	if e := s.SetSpoofing(1, true); e != nil {
		return fail(e)
	}
	for _, cidr := range []string{w.Address, w.Address6} {
		if cidr == "" {
			continue
		}
		p := netip.MustParsePrefix(cidr)
		proto := ipv4.ProtocolNumber
		if p.Addr().Is6() {
			proto = ipv6.ProtocolNumber
		}
		addr := tcpip.ProtocolAddress{Protocol: proto, AddressWithPrefix: tcpip.AddressWithPrefix{Address: tcpip.AddrFromSlice(p.Addr().AsSlice()), PrefixLen: p.Bits()}}
		if e := s.AddProtocolAddress(1, addr, stack.AddressProperties{}); e != nil {
			return fail(e)
		}
	}
	s.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: 1}, {Destination: header.IPv6EmptySubnet, NIC: 1}})
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, tcp.NewForwarder(s, 0, 256, g.tcp).HandlePacket)
	s.SetTransportProtocolHandler(udp.ProtocolNumber, udp.NewForwarder(s, g.udp).HandlePacket)
	return t, nil
}
