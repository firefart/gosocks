package socks

import (
	"bytes"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestParseHeader(t *testing.T) {
	tests := []struct {
		name    string
		buf     []byte
		methods []byte
		wantErr bool
	}{
		{name: "no auth", buf: []byte{0x05, 0x01, 0x00}, methods: []byte{0x00}},
		{name: "only username password", buf: []byte{0x05, 0x01, 0x02}, methods: []byte{0x02}},
		{name: "multiple methods", buf: []byte{0x05, 0x03, 0x02, 0x01, 0x00}, methods: []byte{0x02, 0x01, 0x00}},
		{name: "trailing data is ignored", buf: []byte{0x05, 0x01, 0x02, 0x00}, methods: []byte{0x02}},
		{name: "no methods", buf: []byte{0x05, 0x00}, methods: []byte{}},
		{name: "empty", buf: nil, wantErr: true},
		{name: "too short", buf: []byte{0x05, 0x01}, wantErr: true},
		{name: "fewer methods than announced", buf: []byte{0x05, 0x02, 0x00}, wantErr: true},
		{name: "invalid version", buf: []byte{0x06, 0x01, 0x00}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, err := parseHeader(tt.buf)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !bytes.Equal(h.Methods, tt.methods) {
				t.Errorf("got methods %#v, want %#v", h.Methods, tt.methods)
			}
		})
	}
}

// buildRequest creates a CONNECT request to port 80
func buildRequest(addressType RequestAddressType, addr []byte) []byte {
	buf := []byte{0x05, 0x01, 0x00, addressType.Value()}
	if addressType == RequestAddressTypeDomainname {
		buf = append(buf, byte(len(addr)))
	}
	buf = append(buf, addr...)
	return append(buf, 0x00, 0x50)
}

func TestParseRequest(t *testing.T) {
	domain := func(length int) []byte { return []byte(strings.Repeat("a", length)) }
	tests := []struct {
		name        string
		addressType RequestAddressType
		addr        []byte
	}{
		{"ipv4", RequestAddressTypeIPv4, net.IPv4(127, 0, 0, 1).To4()},
		{"ipv6", RequestAddressTypeIPv6, net.IPv6loopback},
		{"domain", RequestAddressTypeDomainname, []byte("example.com")},
		// the offsets of these exceed 255
		{"domain length 248", RequestAddressTypeDomainname, domain(248)},
		{"domain length 249", RequestAddressTypeDomainname, domain(249)},
		{"domain length 250", RequestAddressTypeDomainname, domain(250)},
		{"domain length 251", RequestAddressTypeDomainname, domain(251)},
		{"domain length 255", RequestAddressTypeDomainname, domain(255)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := buildRequest(tt.addressType, tt.addr)
			r, err := parseRequest(buf)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if r.AddressType != tt.addressType {
				t.Errorf("got address type %#x, want %#x", r.AddressType, tt.addressType)
			}
			if !bytes.Equal(r.DestinationAddress, tt.addr) {
				t.Errorf("got address %q, want %q", r.DestinationAddress, tt.addr)
			}
			if r.DestinationPort != 80 {
				t.Errorf("got port %d, want 80", r.DestinationPort)
			}

			// every truncation must return an error, regardless of spare capacity
			for i := range buf {
				for _, b := range [][]byte{buf[:i], buf[:i:i]} {
					if _, err := parseRequest(b); err == nil {
						t.Errorf("expected an error for request truncated to %d of %d bytes", i, len(buf))
					}
				}
			}
		})
	}
}

func TestParseRequestEmptyDomain(t *testing.T) {
	if _, err := parseRequest(buildRequest(RequestAddressTypeDomainname, nil)); err == nil {
		t.Error("expected an error")
	}
}

func TestHandleConnectMethodNegotiation(t *testing.T) {
	tests := []struct {
		name  string
		hello []byte
		want  []byte
	}{
		{"no auth offered", []byte{0x05, 0x02, 0x02, 0x00}, []byte{0x05, 0x00}},
		{"no methods offered", []byte{0x05, 0x00}, []byte{0x05, 0xff}},
		{"no auth not offered", []byte{0x05, 0x01, 0x02}, []byte{0x05, 0xff}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			p := &Proxy{Timeout: 5 * time.Second, Log: &NilLogger{}}
			go p.handle(context.Background(), server)

			if _, err := client.Write(tt.hello); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, 2)
			if _, err := io.ReadFull(client, got); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, tt.want) {
				t.Errorf("got reply %#v, want %#v", got, tt.want)
			}
		})
	}
}
