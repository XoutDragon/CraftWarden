package forward

// NAT-PMP (RFC 6886): the same in a few bytes, on Apple's routers and others.
// It can't say where a port goes now.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"
)

type pmpRouter struct{ at netip.AddrPort }

var errNoAnswer = errors.New("the router didn't answer")

func findPMP(ctx context.Context, at netip.AddrPort) router {
	r := pmpRouter{at}
	if _, err := r.External(ctx); err != nil {
		return nil
	}
	return r
}

func (pmpRouter) How() string  { return "NAT-PMP" }
func (pmpRouter) Name() string { return "" }

// ask sends a request until there is an answer to it, size bytes long.
func (r pmpRouter) ask(ctx context.Context, request []byte, size int) ([]byte, error) {
	// A connected socket hears only the router.
	conn, err := net.Dial("udp4", r.at.String())
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	buf := make([]byte, 64)
	for wait := 250 * time.Millisecond; wait <= time.Second; wait *= 2 {
		if _, err := conn.Write(request); err != nil {
			return nil, errNoAnswer
		}
		_ = conn.SetReadDeadline(time.Now().Add(wait))
		for {
			n, err := conn.Read(buf)
			if err != nil {
				break
			}
			if n < 4 || buf[0] != 0 || buf[1] != request[1]|128 {
				continue
			}
			switch code := binary.BigEndian.Uint16(buf[2:]); {
			case code == 2:
				return nil, upnpNotAllowed
			case code == 4:
				return nil, upnpFull
			case code != 0:
				return nil, fmt.Errorf("the router refused (NAT-PMP error %d)", code)
			}
			// For a port, the answer repeats which.
			if n < size || len(request) > 2 && [2]byte(buf[8:10]) != [2]byte(request[4:6]) {
				continue
			}
			return buf[:n], nil
		}
	}
	return nil, errNoAnswer
}

func (r pmpRouter) External(ctx context.Context) (netip.Addr, error) {
	b, err := r.ask(ctx, []byte{0, 0}, 12)
	if err != nil {
		return netip.Addr{}, err
	}
	return netip.AddrFrom4([4]byte(b[8:12])), nil
}

func (pmpRouter) Mapping(context.Context, Port) (mapping, bool, error) { return mapping{}, false, nil }

// set asks for a port for some time, or with none gives it up. It returns the
// port the router gave, which can be another.
func (r pmpRouter) set(ctx context.Context, p Port, outside int, d time.Duration) (int, error) {
	b := make([]byte, 12)
	b[1] = 1
	if p.Protocol == "tcp" {
		b[1] = 2
	}
	binary.BigEndian.PutUint16(b[4:], uint16(p.Number))
	binary.BigEndian.PutUint16(b[6:], uint16(outside))
	binary.BigEndian.PutUint32(b[8:], uint32(d/time.Second))
	out, err := r.ask(ctx, b, 16)
	if err != nil {
		return 0, err
	}
	return int(binary.BigEndian.Uint16(out[10:])), nil
}

func (r pmpRouter) Open(ctx context.Context, p Port, _ netip.Addr) (bool, error) {
	got, err := r.set(ctx, p, p.Number, lease)
	if err != nil {
		return false, err
	}
	if got != p.Number {
		_, _ = r.set(ctx, p, 0, 0)
		return false, upnpTaken
	}
	return false, nil
}

func (r pmpRouter) Close(ctx context.Context, p Port) error {
	_, err := r.set(ctx, p, 0, 0)
	return err
}
