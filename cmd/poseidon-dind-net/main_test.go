package main

import (
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestDNSRelay(t *testing.T) {
	for _, tc := range []struct {
		name    string
		allowed string
		want    string
	}{
		{"a container's query is answered", "127.0.0.0/8", "\xab\xcdok"},
		{"a client outside docker's pools gets nothing", "172.16.0.0/12", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream, err := net.ListenPacket("udp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = upstream.Close() }()
			go func() {
				buf := make([]byte, 512)
				if _, from, err := upstream.ReadFrom(buf); err == nil {
					_, _ = upstream.WriteTo([]byte{0xab, 0xcd, 'o', 'k'}, from)
				}
			}()
			relay, err := net.ListenPacket("udp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = relay.Close() }()
			go serveDNS(relay, upstream.LocalAddr().String(), []netip.Prefix{netip.MustParsePrefix(tc.allowed)})

			client, err := net.Dial("udp4", relay.LocalAddr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Close() }()
			_ = client.SetDeadline(time.Now().Add(500 * time.Millisecond))
			if _, err := client.Write([]byte{0xab, 0xcd, 'q'}); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, 512)
			n, _ := client.Read(got)
			if string(got[:n]) != tc.want {
				t.Errorf("got %q, want %q", got[:n], tc.want)
			}
		})
	}
}
