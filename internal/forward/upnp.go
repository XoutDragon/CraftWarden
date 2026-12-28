package forward

// UPnP: the router is found with a question to the local network, describes
// itself in XML and takes orders as XML over HTTP. Whatever answers is only
// believed if it is the router itself, and nothing else is ever fetched.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"craftwarden/internal/apierr"
)

// maxAnswer is far more than any router says.
const maxAnswer = 256 << 10

// routerCalls go straight to the router: not through a proxy, and nowhere it
// points to instead.
var routerCalls = &http.Client{
	Timeout:       5 * time.Second,
	Transport:     &http.Transport{DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var searches = []string{
	"urn:schemas-upnp-org:device:InternetGatewayDevice:1",
	"urn:schemas-upnp-org:device:InternetGatewayDevice:2",
	"upnp:rootdevice",
}

func (f finder) findUPnP(ctx context.Context, at place) router {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: at.local.AsSlice()})
	if err != nil {
		return nil
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	_ = conn.SetReadDeadline(time.Now().Add(f.patience))

	// Asked directly too: a firewall lets in an answer from where the question
	// went, which an answer to a multicast is not.
	to := []netip.AddrPort{netip.AddrPortFrom(at.gateway, uint16(f.ssdpPort))}
	if f.multicast {
		to = append(to, netip.MustParseAddrPort("239.255.255.250:1900"))
	}
	for _, want := range searches {
		ask := "M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 1\r\nST: " + want + "\r\n\r\n"
		for _, a := range to {
			_, _ = conn.WriteToUDPAddrPort([]byte(ask), a)
		}
	}
	tried := map[string]bool{}
	buf := make([]byte, 4096)
	for {
		n, from, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return nil // out of time
		}
		if from.Addr().Unmap() != at.gateway {
			continue
		}
		res, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(buf[:n])), nil)
		if err != nil {
			continue
		}
		where := res.Header.Get("Location")
		if tried[where] || len(tried) >= 5 {
			continue
		}
		tried[where] = true
		if r := describe(ctx, where, at.gateway); r != nil {
			return r
		}
	}
}

// onRouter parses an address, which has to be the router's own.
func onRouter(text string, gateway netip.Addr) (*url.URL, error) {
	u, err := url.Parse(text)
	if err != nil {
		return nil, err
	}
	if a, err := netip.ParseAddr(u.Hostname()); err != nil || a != gateway || u.Scheme != "http" || u.User != nil {
		return nil, errors.New("not an address of the router")
	}
	return u, nil
}

type upnpDevice struct {
	Name     string `xml:"friendlyName"`
	Services []struct {
		Type    string `xml:"serviceType"`
		Control string `xml:"controlURL"`
	} `xml:"serviceList>service"`
	Devices []upnpDevice `xml:"deviceList>device"`
}

// describe reads what a device says about itself, and picks the service that
// opens ports. A router can offer it for several connections, of which the one
// with an address is in use.
func describe(ctx context.Context, where string, gateway netip.Addr) router {
	base, err := onRouter(where, gateway)
	if err != nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
	if err != nil {
		return nil
	}
	res, err := routerCalls.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	var root struct {
		Base   string     `xml:"URLBase"`
		Device upnpDevice `xml:"device"`
	}
	if res.StatusCode != http.StatusOK || readXML(res.Body, &root) != nil {
		return nil
	}
	if root.Base != "" {
		if base, err = onRouter(root.Base, gateway); err != nil {
			return nil
		}
	}
	var found *upnpRouter
	var walk func(d upnpDevice, depth int) bool
	walk = func(d upnpDevice, depth int) bool {
		for _, s := range d.Services {
			if !strings.HasPrefix(s.Type, "urn:schemas-upnp-org:service:WANIPConnection:") &&
				!strings.HasPrefix(s.Type, "urn:schemas-upnp-org:service:WANPPPConnection:") {
				continue
			}
			ref, err := url.Parse(strings.TrimSpace(s.Control))
			if err != nil {
				continue
			}
			control, err := onRouter(base.ResolveReference(ref).String(), gateway)
			if err != nil {
				continue
			}
			r := &upnpRouter{name: apierr.Shorten(strings.TrimSpace(root.Device.Name), 60), service: s.Type, control: control.String()}
			if found == nil {
				found = r
			}
			if a, err := r.External(ctx); err == nil && a.IsValid() && !a.IsUnspecified() {
				found = r
				return true
			}
		}
		for _, inner := range d.Devices {
			if depth < 5 && walk(inner, depth+1) {
				return true
			}
		}
		return false
	}
	walk(root.Device, 0)
	if found == nil {
		return nil // not a nil *upnpRouter in a router
	}
	return found
}

func readXML(r io.Reader, out any) error {
	d := xml.NewDecoder(io.LimitReader(r, maxAnswer))
	d.Strict = false
	// The names that matter are ASCII whatever the router calls its encoding.
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	return d.Decode(out)
}

type upnpRouter struct{ name, service, control string }

func (r *upnpRouter) How() string  { return "UPnP" }
func (r *upnpRouter) Name() string { return r.name }

// upnpError is a refusal, by its number in the UPnP standard.
type upnpError int

const (
	upnpNotAllowed  = upnpError(606)
	upnpNoSuchEntry = upnpError(714)
	upnpTaken       = upnpError(718)
	upnpOnlyForGood = upnpError(725)
	upnpFull        = upnpError(728)
)

func (e upnpError) Error() string {
	switch e {
	case upnpNotAllowed:
		return "the router doesn't let this computer open ports; look for UPnP in its settings"
	case upnpTaken:
		return "the router already uses this port for something else"
	case upnpFull:
		return "the router has no room for another open port"
	}
	return fmt.Sprintf("the router refused (UPnP error %d)", int(e))
}

type arg struct{ name, value string }

// call has the router do something, and is what it answers by name.
func (r *upnpRouter) call(ctx context.Context, action string, args ...arg) (map[string]string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, `<?xml version="1.0"?>`+"\r\n"+`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body><u:%s xmlns:u="`, action)
	_ = xml.EscapeText(&b, []byte(r.service))
	b.WriteString(`">`)
	for _, a := range args {
		fmt.Fprintf(&b, "<%s>", a.name)
		_ = xml.EscapeText(&b, []byte(a.value))
		fmt.Fprintf(&b, "</%s>", a.name)
	}
	fmt.Fprintf(&b, "</u:%s></s:Body></s:Envelope>\r\n", action)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.control, strings.NewReader(b.String()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	// Some routers only know it spelled like this.
	req.Header["SOAPAction"] = []string{`"` + r.service + "#" + action + `"`}
	res, err := routerCalls.Do(req)
	if err != nil {
		return nil, errNoAnswer
	}
	defer res.Body.Close()
	out := leaves(io.LimitReader(res.Body, maxAnswer))
	if res.StatusCode != http.StatusOK {
		if n, err := strconv.Atoi(out["errorCode"]); err == nil {
			return nil, upnpError(n)
		}
		return nil, fmt.Errorf("the router refused (HTTP %d)", res.StatusCode)
	}
	return out, nil
}

// leaves is the text of every element, by its name.
func leaves(r io.Reader) map[string]string {
	out := map[string]string{}
	d := xml.NewDecoder(r)
	d.Strict = false
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	name := ""
	for {
		t, err := d.Token()
		if err != nil {
			return out
		}
		switch t := t.(type) {
		case xml.StartElement:
			name = t.Name.Local
		case xml.EndElement:
			name = ""
		case xml.CharData:
			if name != "" {
				out[name] += strings.TrimSpace(string(t))
			}
		}
	}
}

func (r *upnpRouter) External(ctx context.Context) (netip.Addr, error) {
	out, err := r.call(ctx, "GetExternalIPAddress")
	if err != nil {
		return netip.Addr{}, err
	}
	a, _ := netip.ParseAddr(out["NewExternalIPAddress"]) // empty while it is offline
	return a, nil
}

func (p Port) args() []arg {
	return []arg{{"NewRemoteHost", ""}, {"NewExternalPort", strconv.Itoa(p.Number)}, {"NewProtocol", strings.ToUpper(p.Protocol)}}
}

func (r *upnpRouter) Mapping(ctx context.Context, p Port) (mapping, bool, error) {
	out, err := r.call(ctx, "GetSpecificPortMappingEntry", p.args()...)
	if err == upnpNoSuchEntry {
		return mapping{}, true, nil
	}
	if _, refused := errors.AsType[upnpError](err); refused {
		return mapping{}, false, nil // some can't say, yet do open ports
	}
	if err != nil {
		return mapping{}, false, err
	}
	to, err := netip.ParseAddr(out["NewInternalClient"])
	if err != nil {
		return mapping{}, false, nil
	}
	n, _ := strconv.Atoi(out["NewInternalPort"])
	return mapping{to: to, port: n, ours: out["NewPortMappingDescription"] == mark}, true, nil
}

func (r *upnpRouter) Open(ctx context.Context, p Port, to netip.Addr) (bool, error) {
	open := func(d time.Duration) error {
		_, err := r.call(ctx, "AddPortMapping", append(p.args(), arg{"NewInternalPort", strconv.Itoa(p.Number)},
			arg{"NewInternalClient", to.String()}, arg{"NewEnabled", "1"}, arg{"NewPortMappingDescription", mark},
			arg{"NewLeaseDuration", strconv.Itoa(int(d / time.Second))})...)
		return err
	}
	err := open(lease)
	if err == upnpOnlyForGood {
		return true, open(0)
	}
	return false, err
}

func (r *upnpRouter) Close(ctx context.Context, p Port) error {
	_, err := r.call(ctx, "DeletePortMapping", p.args()...)
	if err == upnpNoSuchEntry {
		return nil
	}
	return err
}
