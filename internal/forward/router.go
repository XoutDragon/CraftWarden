package forward

// Finding the home router, and what it says about the way to the internet.

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Port is a port players or others connect to.
type Port struct {
	Number   int    `json:"port"`
	Protocol string `json:"protocol"` // "tcp" or "udp"
}

func (p Port) String() string { return strings.ToUpper(p.Protocol) + " " + strconv.Itoa(p.Number) }

const (
	// lease is how long the router keeps a port open unless asked again, so
	// that one is not left open by a panel that is gone.
	lease = time.Hour
	// mark names our entries in the router's own list.
	mark = "CraftWarden"
)

// mapping is where a router sends what arrives at one of its ports.
type mapping struct {
	to   netip.Addr // the zero Addr when it is closed
	port int
	ours bool // it carries our mark
}

// router is a home router that opens ports when a program asks.
type router interface {
	// How names the way it is asked, and Name the router itself, if it says.
	How() string
	Name() string
	// External is the router's own address on the far side.
	External(ctx context.Context) (netip.Addr, error)
	// Mapping says where a port goes. known is false if it can't be asked.
	Mapping(ctx context.Context, p Port) (m mapping, known bool, err error)
	// Open sends a port to the same one on this computer. forGood says that the
	// router keeps it until told otherwise.
	Open(ctx context.Context, p Port, to netip.Addr) (forGood bool, err error)
	Close(ctx context.Context, p Port) error
}

// finder looks for the router. Tests put their own in place of the network.
type finder struct {
	gateway           func(ctx context.Context) (netip.Addr, error)
	ssdpPort, pmpPort int
	multicast         bool
	patience          time.Duration // how long a router may take to answer at all
}

func newFinder() finder {
	return finder{gateway: defaultGateway, ssdpPort: 1900, pmpPort: 5351, multicast: true, patience: 2500 * time.Millisecond}
}

// place is where this computer is.
type place struct {
	gateway netip.Addr // the router
	local   netip.Addr // this computer, as the router knows it
}

func (f finder) place(ctx context.Context) (place, error) {
	gateway, err := f.gateway(ctx)
	if err != nil {
		return place{}, err
	}
	// Nothing is sent: this only asks the system which address it would use.
	c, err := net.Dial("udp4", netip.AddrPortFrom(gateway, 9).String())
	if err != nil {
		return place{}, err
	}
	defer c.Close()
	at, err := netip.ParseAddrPort(c.LocalAddr().String())
	return place{gateway: gateway, local: at.Addr().Unmap()}, err
}

// find asks the router both ways at once. UPnP wins, because only it can say
// where a port goes now. It returns nil if there is no answer.
func (f finder) find(ctx context.Context, at place) router {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	other := make(chan router, 1)
	go func() {
		ctx, cancel := context.WithTimeout(ctx, f.patience)
		defer cancel()
		if r := findPMP(ctx, netip.AddrPortFrom(at.gateway, uint16(f.pmpPort))); r != nil {
			other <- r
		}
		close(other)
	}()
	if r := f.findUPnP(ctx, at); r != nil {
		return r
	}
	return <-other
}

// --- What kind of address ---

var (
	carrier = netip.MustParsePrefix("100.64.0.0/10") // shared by a provider's customers
	dsLite  = netip.MustParsePrefix("192.0.0.0/29")  // the same, on providers with IPv6
)

func shared(a netip.Addr) bool { return carrier.Contains(a) || dsLite.Contains(a) }

// public reports an address that the whole internet can reach.
func public(a netip.Addr) bool {
	return a.IsValid() && a.IsGlobalUnicast() && !a.IsPrivate() && !shared(a)
}

// What stands between this computer and the internet.
const (
	WayUnknown = ""       // the router didn't say
	WayGood    = "good"   // the router has a public address
	WayDirect  = "direct" // this computer has one itself
	WayCGNAT   = "cgnat"  // the provider shares one among customers
	WayDouble  = "double" // another router comes after this one
	// WayDiffers is a public address that isn't the one the internet sees.
	WayDiffers = "differs"
	// WayHidden is a router that is online, yet says it has no address. Those
	// with miniupnpd do so when it isn't a public one.
	WayHidden = "hidden"
)

// way judges it from this computer's address, the router's own, and the one
// the internet sees, as far as each is known. asked says that there is a router
// that was asked for its own.
func way(asked bool, local, external, outside netip.Addr) string {
	switch {
	case public(local):
		return WayDirect
	case shared(external):
		return WayCGNAT
	case external.IsPrivate() || external.IsLinkLocalUnicast():
		return WayDouble
	case asked && !public(external) && outside.IsValid():
		return WayHidden
	case !public(external):
		return WayUnknown
	case outside.IsValid() && outside != external:
		return WayDiffers
	}
	return WayGood
}

// --- The router's address, which Go has no way to ask for ---

var errNoGateway = errors.New("this computer has no network connection with a router")

func defaultGateway(ctx context.Context) (netip.Addr, error) {
	var a netip.Addr
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "linux":
		b, err := os.ReadFile("/proc/net/route")
		if err != nil {
			return a, err
		}
		a = gatewayLinux(string(b))
	case "windows":
		b, err := exec.CommandContext(ctx, "route", "print", "-4", "0.0.0.0").Output()
		if err != nil {
			return a, err
		}
		a = gatewayWindows(string(b))
	default:
		b, err := exec.CommandContext(ctx, "/sbin/route", "-n", "get", "default").Output()
		if err != nil {
			return a, errNoGateway
		}
		a = gatewayMac(string(b))
	}
	if !a.IsValid() || a.IsUnspecified() {
		return a, errNoGateway
	}
	return a, nil
}

// best is the route with the lowest metric.
type best struct {
	addr   netip.Addr
	metric int
}

func (b *best) offer(a netip.Addr, metric int) {
	if a.Is4() && !a.IsUnspecified() && (!b.addr.IsValid() || metric < b.metric) {
		b.addr, b.metric = a, metric
	}
}

// gatewayLinux reads /proc/net/route: the interface, then the destination and
// the gateway as hexadecimal numbers in the computer's own byte order.
func gatewayLinux(table string) netip.Addr {
	var b best
	for line := range strings.Lines(table) {
		f := strings.Fields(line)
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		raw, err := hex.DecodeString(f[2])
		metric, err2 := strconv.Atoi(f[6])
		if err != nil || err2 != nil || len(raw) != 4 {
			continue
		}
		slices.Reverse(raw) // every system CraftWarden is built for is little-endian
		b.offer(netip.AddrFrom4([4]byte(raw)), metric)
	}
	return b.addr
}

// gatewayWindows reads the lines "0.0.0.0 0.0.0.0 GATEWAY INTERFACE METRIC",
// whose words are the same in every language.
func gatewayWindows(out string) netip.Addr {
	var b best
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		if len(f) != 5 || f[0] != "0.0.0.0" || f[1] != "0.0.0.0" {
			continue
		}
		a, err := netip.ParseAddr(f[2])
		metric, err2 := strconv.Atoi(f[4])
		if err == nil && err2 == nil {
			b.offer(a, metric)
		}
	}
	return b.addr
}

func gatewayMac(out string) netip.Addr {
	for line := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "gateway:"); ok {
			if a, err := netip.ParseAddr(strings.TrimSpace(v)); err == nil && a.Is4() {
				return a
			}
		}
	}
	return netip.Addr{}
}
