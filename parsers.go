package socks

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// readMore reads exactly n bytes and appends them to buf
func readMore(r io.Reader, buf []byte, n int) ([]byte, error) {
	ret := make([]byte, len(buf)+n)
	copy(ret, buf)
	if _, err := io.ReadFull(r, ret[len(buf):]); err != nil {
		return nil, err
	}
	return ret, nil
}

// readHeader reads exactly one header (version, number of methods, methods).
// The content is validated by parseHeader.
func readHeader(r io.Reader) ([]byte, error) {
	buf, err := readMore(r, nil, 2)
	if err != nil {
		return nil, err
	}
	if v := Version(buf[0]); v != Version4 && v != Version5 {
		// not a socks client, so the length can not be trusted
		return buf, nil
	}
	return readMore(r, buf, int(buf[1]))
}

// readRequest reads exactly one request, so data the client sends right after
// it stays in the connection. The content is validated by parseRequest.
func readRequest(r io.Reader) ([]byte, error) {
	buf, err := readMore(r, nil, 4)
	if err != nil {
		return nil, err
	}
	switch RequestAddressType(buf[3]) {
	case RequestAddressTypeIPv4:
		return readMore(r, buf, 4+2)
	case RequestAddressTypeIPv6:
		return readMore(r, buf, 16+2)
	case RequestAddressTypeDomainname:
		buf, err = readMore(r, buf, 1)
		if err != nil {
			return nil, err
		}
		return readMore(r, buf, int(buf[4])+2)
	default:
		// unknown length
		return buf, nil
	}
}

/*
	+----+-----+-------+------+----------+----------+
	|VER | CMD |  RSV  | ATYP | DST.ADDR | DST.PORT |
	+----+-----+-------+------+----------+----------+
	| 1  |  1  | X'00' |  1   | Variable |    2     |
	+----+-----+-------+------+----------+----------+

o  VER    protocol version: X'05'
o  CMD

	o  CONNECT X'01'
	o  BIND X'02'
	o  UDP ASSOCIATE X'03'

o  RSV    RESERVED
o  ATYP   address type of following address

	o  IP V4 address: X'01'
	o  DOMAINNAME: X'03'
	o  IP V6 address: X'04'

o  DST.ADDR       desired destination address
o  DST.PORT desired destination port in network octet

	order

In an address field (DST.ADDR, BND.ADDR), the ATYP field specifies
the type of address contained within the field:

	o  X'01'

the address is a version-4 IP address, with a length of 4 octets

	o  X'03'

the address field contains a fully-qualified domain name.  The first
octet of the address field contains the number of octets of name that
follow, there is no terminating NUL octet.

	o  X'04'

the address is a version-6 IP address, with a length of 16 octets.
*/
func parseRequest(buf []byte) (*Request, *Error) {
	r := &Request{}
	if len(buf) < 4 {
		return nil, NewError(RequestReplyConnectionRefused, fmt.Errorf("invalid request header length (%d)", len(buf)))
	}
	version := buf[0]
	switch version {
	case byte(Version4):
		r.Version = Version4
	case byte(Version5):
		r.Version = Version5
	default:
		return nil, NewError(RequestReplyConnectionRefused, fmt.Errorf("invalid Socks version %#x", version))
	}
	cmd := buf[1]
	switch cmd {
	case byte(RequestCmdConnect):
		r.Command = RequestCmdConnect
	// case byte(RequestCmdBind):
	// 	r.Command = RequestCmdBind
	// case byte(RequestCmdAssociate):
	// 	r.Command = RequestCmdAssociate
	default:
		return nil, NewError(RequestReplyCommandNotSupported, fmt.Errorf("command %#x not supported", cmd))
	}
	addresstype := buf[3]
	switch addresstype {
	case byte(RequestAddressTypeIPv4):
		r.AddressType = RequestAddressTypeIPv4
	case byte(RequestAddressTypeIPv6):
		r.AddressType = RequestAddressTypeIPv6
	case byte(RequestAddressTypeDomainname):
		r.AddressType = RequestAddressTypeDomainname
	default:
		return nil, NewError(RequestReplyAddressTypeNotSupported, fmt.Errorf("AddressType %#x not supported", addresstype))
	}

	switch r.AddressType {
	case RequestAddressTypeIPv4:
		if len(buf) < 10 {
			return nil, NewError(RequestReplyGeneralFailure, fmt.Errorf("invalid IPv4 request length (%d)", len(buf)))
		}
		r.DestinationAddress = buf[4:8]
		p := buf[8:10]
		r.DestinationPort = binary.BigEndian.Uint16(p)
	case RequestAddressTypeIPv6:
		if len(buf) < 22 {
			return nil, NewError(RequestReplyGeneralFailure, fmt.Errorf("invalid IPv6 request length (%d)", len(buf)))
		}
		r.DestinationAddress = buf[4:20]
		p := buf[20:22]
		r.DestinationPort = binary.BigEndian.Uint16(p)
	case RequestAddressTypeDomainname:
		if len(buf) < 5 {
			return nil, NewError(RequestReplyGeneralFailure, fmt.Errorf("invalid domain request length (%d)", len(buf)))
		}
		// use int as the offsets below can overflow a byte
		addrLen := int(buf[4])
		if addrLen == 0 {
			// would be dialed as localhost
			return nil, NewError(RequestReplyGeneralFailure, errors.New("empty domain name"))
		}
		if len(buf) < 5+addrLen+2 {
			return nil, NewError(RequestReplyGeneralFailure, fmt.Errorf("invalid domain request length (%d)", len(buf)))
		}
		r.DestinationAddress = buf[5 : 5+addrLen]
		p := buf[5+addrLen : 5+addrLen+2]
		r.DestinationPort = binary.BigEndian.Uint16(p)
	default:
		return nil, NewError(RequestReplyAddressTypeNotSupported, fmt.Errorf("AddressType %#x not supported", addresstype))
	}

	return r, nil
}

func parseHeader(buf []byte) (Header, error) {
	h := Header{}
	if len(buf) < 2 {
		return h, fmt.Errorf("invalid socks header")
	}
	version := buf[0]
	switch version {
	case byte(Version4):
		h.Version = Version4
	case byte(Version5):
		h.Version = Version5
	default:
		return h, fmt.Errorf("could not get socks version from header")
	}
	numMethods := buf[1]
	if len(buf) < int(numMethods)+2 {
		return h, fmt.Errorf("invalid socks header")
	}
	h.Methods = make([]byte, numMethods)
	copy(h.Methods, buf[2:])
	return h, nil
}
