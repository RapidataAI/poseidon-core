// Command poseidon-dind-net carries a gVisor dind sidecar's container traffic from the pod's own network
// stack: redirected TCP is dialled to its original destination, redirected DNS is relayed to the pod resolver.
package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	tcpListen   = ":15001"
	dnsListen   = ":15053"
	resolvConf  = "/etc/resolv.conf"
	dialTimeout = 10 * time.Second
	dnsTimeout  = 2 * time.Second
)

// dockerPools are docker's default address pools, the sources the sidecar's REDIRECT rules match.
var dockerPools = []netip.Prefix{netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16")}

func main() {
	log.SetFlags(0)
	log.SetPrefix("poseidon-dind-net: ")
	// The pod's stderr is recorded as errors, so what only reports progress goes to stdout.
	info := log.New(os.Stdout, log.Prefix(), 0)

	ln, err := net.Listen("tcp4", tcpListen)
	if err != nil {
		log.Fatal(err)
	}
	if upstream, err := resolver(resolvConf); err != nil {
		log.Printf("no DNS relay: %v", err)
	} else if pc, err := net.ListenPacket("udp4", dnsListen); err != nil {
		log.Printf("no DNS relay: %v", err)
	} else {
		go serveDNS(pc, upstream, dockerPools)
		info.Printf("dns on %s via %s", dnsListen, upstream)
	}
	info.Printf("tcp on %s", tcpListen)
	log.Fatal(serveTCP(ln))
}

func resolver(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "nameserver" {
			if addr, err := netip.ParseAddr(f[1]); err == nil && addr.Is4() {
				return net.JoinHostPort(f[1], "53"), nil
			}
		}
	}
	return "", fmt.Errorf("no IPv4 nameserver in %s", path)
}

func serveTCP(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go relayTCP(conn.(*net.TCPConn))
	}
}

func relayTCP(in *net.TCPConn) {
	defer func() { _ = in.Close() }()
	dst, err := originalDst(in)
	if err != nil {
		log.Printf("original destination of %s: %v", in.RemoteAddr(), err)
		return
	}
	// A connection made straight to the listener was never redirected, and nothing forwarded is bound for
	// the pod's loopback, where dockerd's API listens.
	if dst == in.LocalAddr().(*net.TCPAddr).AddrPort() || dst.Addr().IsLoopback() || dst.Addr().IsUnspecified() {
		return
	}
	out, err := net.DialTimeout("tcp4", dst.String(), dialTimeout)
	if err != nil {
		// A reset, so the container sees its connection fail as it would have without the relay.
		_ = in.SetLinger(0)
		return
	}
	defer func() { _ = out.Close() }()
	done := make(chan struct{}, 2)
	pipe := func(to, from *net.TCPConn) {
		_, _ = io.Copy(to, from)
		_ = to.CloseWrite()
		done <- struct{}{}
	}
	go pipe(out.(*net.TCPConn), in)
	go pipe(in, out.(*net.TCPConn))
	<-done
	<-done
}

// originalDst reads where a REDIRECTed connection was headed (SO_ORIGINAL_DST, a sockaddr_in).
func originalDst(c *net.TCPConn) (netip.AddrPort, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return netip.AddrPort{}, err
	}
	var mreq *unix.IPv6Mreq
	var serr error
	if err := raw.Control(func(fd uintptr) {
		// The 16-byte sockaddr_in fits the IPv6Mreq the unix package exposes for a raw getsockopt.
		mreq, serr = unix.GetsockoptIPv6Mreq(int(fd), unix.IPPROTO_IP, unix.SO_ORIGINAL_DST)
	}); err != nil {
		return netip.AddrPort{}, err
	}
	if serr != nil {
		return netip.AddrPort{}, serr
	}
	b := mreq.Multiaddr
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte(b[4:8])), binary.BigEndian.Uint16(b[2:4])), nil
}

func serveDNS(pc net.PacketConn, upstream string, allowed []netip.Prefix) {
	buf := make([]byte, 65535)
	for {
		n, client, err := pc.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		if !from(client, allowed) {
			continue
		}
		go func(query []byte) {
			if answer, err := askDNS(upstream, query); err == nil {
				_, _ = pc.WriteTo(answer, client)
			}
		}(append([]byte(nil), buf[:n]...))
	}
}

func from(client net.Addr, allowed []netip.Prefix) bool {
	udp, ok := client.(*net.UDPAddr)
	if !ok {
		return false
	}
	addr := udp.AddrPort().Addr().Unmap()
	for _, p := range allowed {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// askDNS relays one query; a lost answer is the client resolver's to ask again.
func askDNS(upstream string, query []byte) ([]byte, error) {
	conn, err := net.Dial("udp4", upstream)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(dnsTimeout))
	if _, err := conn.Write(query); err != nil {
		return nil, err
	}
	answer := make([]byte, 65535)
	n, err := conn.Read(answer)
	if err != nil {
		return nil, err
	}
	return answer[:n], nil
}
