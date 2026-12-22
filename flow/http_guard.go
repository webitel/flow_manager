package flow

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/model"
)

const (
	httpRequestMaxRedirects        = 10
	httpRequestDefaultMaxTimeout   = 30 * time.Second
	httpRequestDefaultMaxRespBytes = 10 << 20
)

var (
	errHttpRequestAddrDenied    = errors.New("destination address is not allowed")
	errHttpRequestRespTooLarge  = errors.New("response body exceeds the size limit")
	errHttpRequestSchemeDenied  = errors.New("only http and https schemes are allowed")
	errHttpRequestManyRedirects = fmt.Errorf("stopped after %d redirects", httpRequestMaxRedirects)
)

// Ranges that net/netip has no predicate for. Loopback, RFC1918, fc00::/7,
// link-local, multicast and unspecified are covered by isDeniedAddr itself.
var httpRequestDeniedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	// local-use NAT64 (RFC 8215), the IPv4 embedding depends on the deployment
	netip.MustParsePrefix("64:ff9b:1::/48"),
}

// IPv6 ranges that carry an IPv4 address: the embedded one is what is reached.
var (
	httpRequestNAT64Prefix = netip.MustParsePrefix("64:ff9b::/96") // RFC 6052, low 32 bits
	httpRequest6to4Prefix  = netip.MustParsePrefix("2002::/16")    // RFC 3056, bits 16-47
)

// httpGuard builds clients for the httpRequest app that can't reach the
// platform's internal network (SSRF). The destination IP is checked at dial
// time, after DNS resolution, so redirects and DNS rebinding are covered too.
type httpGuard struct {
	allowed      []netip.Prefix
	maxTimeout   time.Duration
	maxRespBytes int64

	baseProxy  func(*http.Request) (*url.URL, error)
	dialer     *net.Dialer
	proxyAddrs sync.Map // host:port of proxies returned by baseProxy
	transports sync.Map // httpTransportKey -> *http.Transport
}

type httpTransportKey struct {
	skipVerify    bool
	renegotiation string
}

func newHttpGuard(cfg model.HttpRequestSettings) *httpGuard {
	g := &httpGuard{
		maxTimeout:   time.Duration(cfg.MaxTimeout) * time.Millisecond,
		maxRespBytes: cfg.MaxResponseSize,
	}
	if g.maxTimeout <= 0 {
		g.maxTimeout = httpRequestDefaultMaxTimeout
	}
	if g.maxRespBytes <= 0 {
		g.maxRespBytes = httpRequestDefaultMaxRespBytes
	}

	// the env/flag provider passes "a,b" as a single element
	for _, s := range strings.Split(strings.Join(cfg.AllowedNets, ","), ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		p, err := parseAllowedNet(s)
		if err != nil {
			wlog.Error(fmt.Sprintf("http_request: skip allowed net %q", s), wlog.Err(err))
			continue
		}
		g.allowed = append(g.allowed, p)
	}

	// http.DefaultTransport is hooked to the proxy manager by now, keep its
	// proxy func so the watched proxy settings still apply.
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		g.baseProxy = t.Proxy
	}

	g.dialer = &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   g.dialControl,
	}

	return g
}

func parseAllowedNet(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, err
		}
		if !p.Addr().Is4In6() {
			return p.Masked(), nil
		}
		if p.Bits() < 96 {
			return netip.Prefix{}, fmt.Errorf("mapped prefix %s is wider than ::ffff:0:0/96", s)
		}
		return netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96).Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	a = a.Unmap()
	return netip.PrefixFrom(a, a.BitLen()), nil
}

func (g *httpGuard) isAllowedAddr(a netip.Addr) bool {
	// ::ffff:127.0.0.1 must be judged as 127.0.0.1, 64:ff9b::a00:1 as 10.0.0.1
	a = a.Unmap().WithZone("")
	if v4, ok := embeddedIPv4(a); ok {
		a = v4
	}
	for _, p := range g.allowed {
		if p.Contains(a) {
			return true
		}
	}
	return !isDeniedAddr(a)
}

func isDeniedAddr(a netip.Addr) bool {
	if !a.IsValid() || a.IsUnspecified() || a.IsLoopback() || a.IsPrivate() ||
		a.IsLinkLocalUnicast() || a.IsMulticast() || !a.IsGlobalUnicast() {
		return true
	}
	for _, p := range httpRequestDeniedPrefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// embeddedIPv4 extracts the IPv4 address of NAT64 and 6to4 addresses.
func embeddedIPv4(a netip.Addr) (netip.Addr, bool) {
	b := a.As16()
	switch {
	case httpRequestNAT64Prefix.Contains(a):
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	case httpRequest6to4Prefix.Contains(a):
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), true
	}
	return netip.Addr{}, false
}

// dialControl runs on the already resolved address right before connect.
func (g *httpGuard) dialControl(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", errHttpRequestAddrDenied, address)
	}
	if !g.isAllowedAddr(ap.Addr()) {
		return fmt.Errorf("%w: %s", errHttpRequestAddrDenied, ap.Addr())
	}
	return nil
}

func (g *httpGuard) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if _, ok := g.proxyAddrs.Load(addr); ok {
		// operator-configured proxy, usually in a private network
		var d net.Dialer
		d.Timeout, d.KeepAlive = g.dialer.Timeout, g.dialer.KeepAlive
		return d.DialContext(ctx, network, addr)
	}
	return g.dialer.DialContext(ctx, network, addr)
}

// proxy delegates to the proxy manager. When the request goes through a proxy
// the target is resolved and checked here, as the proxy does the real dial.
func (g *httpGuard) proxy(req *http.Request) (*url.URL, error) {
	if g.baseProxy == nil {
		return nil, nil
	}
	u, err := g.baseProxy(req)
	if err != nil || u == nil {
		return u, err
	}
	if err = g.checkHost(req.Context(), req.URL.Hostname()); err != nil {
		return nil, err
	}
	g.proxyAddrs.Store(proxyDialAddr(u), struct{}{})
	return u, nil
}

func (g *httpGuard) checkHost(ctx context.Context, host string) error {
	if a, err := netip.ParseAddr(host); err == nil {
		if !g.isAllowedAddr(a) {
			return fmt.Errorf("%w: %s", errHttpRequestAddrDenied, a)
		}
		return nil
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return err
	}
	for _, a := range addrs {
		if !g.isAllowedAddr(a) {
			return fmt.Errorf("%w: %s resolves to %s", errHttpRequestAddrDenied, host, a)
		}
	}
	return nil
}

// proxyDialAddr matches the address http.Transport dials for a proxy URL.
func proxyDialAddr(u *url.URL) string {
	port := u.Port()
	if port == "" {
		switch u.Scheme {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}

func (g *httpGuard) transport(key httpTransportKey) *http.Transport {
	if t, ok := g.transports.Load(key); ok {
		return t.(*http.Transport)
	}

	var t *http.Transport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		t = dt.Clone()
	} else {
		t = &http.Transport{}
	}
	t.Proxy = g.proxy
	t.DialContext = g.dialContext
	t.DialTLSContext = nil
	t.MaxResponseHeaderBytes = 1 << 20

	if key.skipVerify || key.renegotiation != "" {
		c := &tls.Config{
			InsecureSkipVerify: key.skipVerify,
		}
		switch key.renegotiation {
		case "renegotiateNever":
			c.Renegotiation = tls.RenegotiateNever
		case "renegotiateOnceAsClient":
			c.Renegotiation = tls.RenegotiateOnceAsClient
		case "renegotiateFreelyAsClient":
			c.Renegotiation = tls.RenegotiateFreelyAsClient
		}
		t.TLSClientConfig = c
	}

	actual, _ := g.transports.LoadOrStore(key, t)
	return actual.(*http.Transport)
}

func (g *httpGuard) client(props map[string]any) *http.Client {
	timeout := time.Duration(model.IntValueFromMap("timeout", props, 1000)) * time.Millisecond
	if timeout <= 0 || timeout > g.maxTimeout {
		timeout = g.maxTimeout
	}

	return &http.Client{
		Timeout: timeout,
		Transport: g.transport(httpTransportKey{
			skipVerify:    model.StringValueFromMap("insecureSkipVerify", props, "") == "true",
			renegotiation: model.StringValueFromMap("renegotiation", props, ""),
		}),
		CheckRedirect: checkHttpRedirect,
	}
}

func checkHttpRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= httpRequestMaxRedirects {
		return errHttpRequestManyRedirects
	}
	return validateHttpURL(req.URL)
}

func validateHttpURL(u *url.URL) error {
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return errHttpRequestSchemeDenied
	}
	if u.Hostname() == "" {
		return errors.New("url host is required")
	}
	return nil
}

func (g *httpGuard) limitBody(r io.Reader) io.Reader {
	return &limitedBody{r: r, n: g.maxRespBytes}
}

// limitedBody fails instead of silently truncating, so a cut JSON/XML
// document is never parsed into variables.
type limitedBody struct {
	r io.Reader
	n int64
}

func (l *limitedBody) Read(p []byte) (int, error) {
	if l.n < 0 {
		return 0, errHttpRequestRespTooLarge
	}
	if int64(len(p)) > l.n+1 {
		p = p[:l.n+1]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	if l.n < 0 {
		return n, errHttpRequestRespTooLarge
	}
	return n, err
}
