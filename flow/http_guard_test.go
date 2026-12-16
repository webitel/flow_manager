package flow

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/webitel/flow_manager/model"
)

func TestHttpGuardIsAllowedAddr(t *testing.T) {
	g := newHttpGuard(model.HttpRequestSettings{})

	denied := []string{
		"127.0.0.1", "127.255.0.1", "::1",
		"10.1.2.3", "172.16.0.1", "172.31.255.255", "192.168.1.1",
		"100.64.0.1", "100.127.255.255",
		"169.254.169.254", "fe80::1", "fe80::1%eth0",
		"fc00::1", "fd12:3456::1",
		"0.0.0.0", "0.1.2.3", "::",
		"224.0.0.1", "239.255.255.250", "ff02::1", "255.255.255.255",
		"::ffff:127.0.0.1", "::ffff:169.254.169.254", "::ffff:10.0.0.1",
		"64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", "64:ff9b::a00:1", "64:ff9b:1::808:808",
		"2002:7f00:1::1", "2002:a00:1::", "2002:a9fe:a9fe::1",
	}
	for _, s := range denied {
		if g.isAllowedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s must be denied", s)
		}
	}

	allowed := []string{
		"8.8.8.8", "1.1.1.1", "100.63.255.255", "100.128.0.1", "172.32.0.1",
		"2001:4860:4860::8888", "::ffff:8.8.8.8",
		"64:ff9b::808:808", "2002:808:808::1",
	}
	for _, s := range allowed {
		if !g.isAllowedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s must be allowed", s)
		}
	}
}

func TestHttpGuardAllowedNets(t *testing.T) {
	g := newHttpGuard(model.HttpRequestSettings{
		AllowedNets: []string{"10.10.0.0/16, 192.168.1.5 ", "::ffff:172.16.0.0/108", "bad", ""},
	})
	if len(g.allowed) != 3 {
		t.Fatalf("expected 3 parsed nets, got %v", g.allowed)
	}

	for _, s := range []string{"10.10.1.1", "192.168.1.5", "::ffff:192.168.1.5", "172.16.3.3", "64:ff9b::a0a:101"} {
		if !g.isAllowedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s must be allowed by config", s)
		}
	}
	for _, s := range []string{"10.11.1.1", "192.168.1.6", "127.0.0.1"} {
		if g.isAllowedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s must stay denied", s)
		}
	}
}

func TestValidateHttpURL(t *testing.T) {
	for _, s := range []string{"http://example.com", "HTTPS://example.com:8443/x"} {
		u, _ := url.Parse(s)
		if err := validateHttpURL(u); err != nil {
			t.Errorf("%s: unexpected %v", s, err)
		}
	}
	for _, s := range []string{"file:///etc/passwd", "gopher://x", "ftp://example.com", "/relative", "http://"} {
		u, _ := url.Parse(s)
		if err := validateHttpURL(u); err == nil {
			t.Errorf("%s must be rejected", s)
		}
	}
}

func TestHttpGuardClientTimeout(t *testing.T) {
	g := newHttpGuard(model.HttpRequestSettings{MaxTimeout: 5000})
	cases := map[any]int64{nil: 1000, 2000: 2000, 60000: 5000, 0: 5000, -1: 5000}
	for in, want := range cases {
		props := map[string]any{}
		if in != nil {
			props["timeout"] = in
		}
		if got := g.client(props).Timeout.Milliseconds(); got != want {
			t.Errorf("timeout %v: got %d, want %d", in, got, want)
		}
	}
}

func TestHttpGuardDialDenied(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()

	g := newHttpGuard(model.HttpRequestSettings{})
	g.baseProxy = nil
	_, err := g.client(nil).Get(srv.URL)
	if !errors.Is(err, errHttpRequestAddrDenied) {
		t.Fatalf("loopback must be denied, got %v", err)
	}

	g = newHttpGuard(model.HttpRequestSettings{AllowedNets: []string{"127.0.0.1"}})
	g.baseProxy = nil
	res, err := g.client(nil).Get(srv.URL)
	if err != nil {
		t.Fatalf("allowed by config, got %v", err)
	}
	res.Body.Close()
}

func TestHttpGuardRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal":
			http.Redirect(w, r, "http://127.0.0.2:1/", http.StatusFound)
		case "/file":
			http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
		default:
			http.Redirect(w, r, r.URL.Path, http.StatusFound)
		}
	}))
	defer srv.Close()

	g := newHttpGuard(model.HttpRequestSettings{AllowedNets: []string{"127.0.0.1/32"}})
	g.baseProxy = nil
	c := g.client(nil)

	if _, err := c.Get(srv.URL + "/internal"); !errors.Is(err, errHttpRequestAddrDenied) {
		t.Errorf("redirect to denied address: got %v", err)
	}
	if _, err := c.Get(srv.URL + "/file"); !errors.Is(err, errHttpRequestSchemeDenied) {
		t.Errorf("redirect to file scheme: got %v", err)
	}
	if _, err := c.Get(srv.URL + "/loop"); !errors.Is(err, errHttpRequestManyRedirects) {
		t.Errorf("redirect loop: got %v", err)
	}
}

func TestHttpGuardProxy(t *testing.T) {
	var proxied []string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied = append(proxied, r.URL.String())
		_, _ = io.WriteString(w, "via proxy")
	}))
	defer proxySrv.Close()
	proxyURL, _ := url.Parse(proxySrv.URL)

	g := newHttpGuard(model.HttpRequestSettings{})
	g.baseProxy = http.ProxyURL(proxyURL)
	c := g.client(nil)

	// the proxy itself lives on loopback and is still reachable
	res, err := c.Get("http://203.0.113.10/path")
	if err != nil {
		t.Fatalf("public target via proxy: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if string(body) != "via proxy" || len(proxied) != 1 {
		t.Fatalf("unexpected proxy result %q %v", body, proxied)
	}

	// the target is checked before it is handed to the proxy
	for _, target := range []string{"http://169.254.169.254/latest/meta-data/", "http://[::1]/", "http://localhost/"} {
		if _, err = c.Get(target); !errors.Is(err, errHttpRequestAddrDenied) {
			t.Errorf("%s via proxy: got %v", target, err)
		}
	}
	if len(proxied) != 1 {
		t.Errorf("denied targets reached the proxy: %v", proxied)
	}
}

func TestLimitedBody(t *testing.T) {
	g := newHttpGuard(model.HttpRequestSettings{MaxResponseSize: 10})

	b, err := io.ReadAll(g.limitBody(strings.NewReader("0123456789")))
	if err != nil || string(b) != "0123456789" {
		t.Fatalf("exact limit: %q %v", b, err)
	}

	_, err = io.ReadAll(g.limitBody(strings.NewReader("0123456789A")))
	if !errors.Is(err, errHttpRequestRespTooLarge) {
		t.Fatalf("over limit: got %v", err)
	}
}
