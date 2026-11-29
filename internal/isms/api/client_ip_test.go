package api

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
)

// c.RealIP() keys the auth rate limits, so a client must not be able to choose
// it. These pin who is believed: only forwarding headers from a trusted proxy.

type ipReq struct {
	remote string
	hdr    [][2]string // added in order, so a name may repeat
}

func (r ipReq) build() *http.Request {
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = r.remote
	for _, h := range r.hdr {
		req.Header.Add(h[0], h[1])
	}
	return req
}

func TestClientIPExtractor(t *testing.T) {
	const (
		xff = "X-Forwarded-For"
		xri = "X-Real-Ip"
		cf  = "Cf-Connecting-Ip"
	)
	h := func(kv ...string) [][2]string {
		var out [][2]string
		for i := 0; i < len(kv); i += 2 {
			out = append(out, [2]string{kv[i], kv[i+1]})
		}
		return out
	}
	tests := []struct {
		name    string
		trusted string // ISMS_TRUSTED_PROXIES; "" = default
		cf      bool
		req     ipReq
		want    string
	}{
		{"untrusted peer, forged XFF", "", false, ipReq{"198.51.100.4:1000", h(xff, "203.0.113.7")}, "198.51.100.4"},
		{"untrusted peer, forged X-Real-Ip", "", false, ipReq{"198.51.100.4:1000", h(xri, "203.0.113.7")}, "198.51.100.4"},
		{"untrusted peer, forged Cf-Connecting-Ip", "", false, ipReq{"198.51.100.4:1000", h(cf, "203.0.113.7")}, "198.51.100.4"},
		{"untrusted peer, cf switch on, forged Cf", "", true, ipReq{"198.51.100.4:1000", h(cf, "203.0.113.7")}, "198.51.100.4"},
		{"untrusted peer, X-Real-Ip x", "", false, ipReq{"198.51.100.4:1000", h(xri, "x")}, "198.51.100.4"},
		{"nginx append", "", false, ipReq{"127.0.0.1:1000", h(xff, "203.0.113.7, 198.51.100.9")}, "198.51.100.9"},
		{"caddy passes forged X-Real-Ip", "", false, ipReq{"127.0.0.1:1000", h(xff, "198.51.100.9", xri, "203.0.113.7")}, "198.51.100.9"},
		{"no XFF, X-Real-Ip valid", "", false, ipReq{"127.0.0.1:1000", h(xri, "198.51.100.9")}, "198.51.100.9"},
		{"no XFF, X-Real-Ip x", "", false, ipReq{"127.0.0.1:1000", h(xri, "x")}, "127.0.0.1"},
		{"inner proxy trusted", "", false, ipReq{"127.0.0.1:1000", h(xff, "198.51.100.9, 10.0.0.2")}, "198.51.100.9"},
		{"garbage left of client", "", false, ipReq{"127.0.0.1:1000", h(xff, "garbage, 198.51.100.9")}, "198.51.100.9"},
		{"garbage right of client", "", false, ipReq{"127.0.0.1:1000", h(xff, "198.51.100.9, garbage")}, "127.0.0.1"},
		{"garbage after trusted hop", "", false, ipReq{"127.0.0.1:1000", h(xff, "198.51.100.9, garbage, 10.0.0.2")}, "10.0.0.2"},
		{"two XFF lines", "", false, ipReq{"127.0.0.1:1000", h(xff, "203.0.113.7", xff, "198.51.100.9, 10.0.0.2")}, "198.51.100.9"},
		{"all trusted", "", false, ipReq{"127.0.0.1:1000", h(xff, "10.0.0.5, 10.0.0.2")}, "10.0.0.5"},
		{"cf off ignored", "", false, ipReq{"127.0.0.1:1000", h(cf, "203.0.113.7", xff, "198.51.100.9")}, "198.51.100.9"},
		{"cf off, no XFF", "", false, ipReq{"127.0.0.1:1000", h(cf, "203.0.113.7")}, "127.0.0.1"},
		{"cf on, trusted peer", "", true, ipReq{"127.0.0.1:1000", h(cf, "203.0.113.7", xff, "198.51.100.9")}, "203.0.113.7"},
		{"cf on, invalid falls to XFF", "", true, ipReq{"127.0.0.1:1000", h(cf, "x", xff, "198.51.100.9")}, "198.51.100.9"},
		{"ipv6 peer trusted", "", false, ipReq{"[::1]:5000", h(xff, "2001:db8::1")}, "2001:db8::1"},
		{"ipv6 bracketed XFF entry", "", false, ipReq{"[::1]:5000", h(xff, "[2001:db8::1]")}, "2001:db8::1"},
		{"ipv6 untrusted peer", "", false, ipReq{"[2001:db8::9]:5000", h(xff, "203.0.113.7")}, "2001:db8::9"},
		{"ipv4-mapped peer trusted", "", false, ipReq{"[::ffff:127.0.0.1]:5000", h(xff, "198.51.100.9")}, "198.51.100.9"},
		{"ipv4-mapped XFF entry", "", false, ipReq{"127.0.0.1:1000", h(xff, "::ffff:198.51.100.9")}, "198.51.100.9"},
		{"ipv4-mapped untrusted peer", "", false, ipReq{"[::ffff:198.51.100.4]:5000", h(xff, "203.0.113.7")}, "198.51.100.4"},
		{"remote without port", "", false, ipReq{"198.51.100.4", nil}, "198.51.100.4"},
		{"custom set replaces default", "127.0.0.1", false, ipReq{"192.168.1.5:1000", h(xff, "203.0.113.7")}, "192.168.1.5"},
		{"custom set trusts its peer", "203.0.113.0/24", false, ipReq{"203.0.113.2:1000", h(xff, "198.51.100.9")}, "198.51.100.9"},
		{"custom set, default hop is now untrusted", "127.0.0.1", false, ipReq{"127.0.0.1:1000", h(xff, "198.51.100.9, 10.0.0.2")}, "10.0.0.2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := parseTrustedProxies(tt.trusted)
			if err != nil {
				t.Fatal(err)
			}
			if got := clientIPExtractor(p, tt.cf)(tt.req.build()); got != tt.want {
				t.Errorf("client IP = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseTrustedProxies(t *testing.T) {
	got, err := parseTrustedProxies(" 10.0.0.1 , 192.0.2.0/24,2001:db8::/32, ::1 ")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"10.0.0.1/32", "192.0.2.0/24", "2001:db8::/32", "::1/128"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Errorf("entry %d = %s, want %s", i, got[i], want[i])
		}
	}

	for _, empty := range []string{"", "  "} {
		def, err := parseTrustedProxies(empty)
		if err != nil || len(def) != len(defaultTrustedProxies) {
			t.Errorf("%q: want the default set, got %v, %v", empty, def, err)
		}
	}

	for _, bad := range []string{"10.0.0.0/33", "nope", "1.2.3", "10.0.0.1,,", "10.0.0.1, nope", "::ffff:0:0/95"} {
		_, err := parseTrustedProxies(bad)
		if err == nil {
			t.Errorf("%q: want an error", bad)
			continue
		}
		if !strings.Contains(err.Error(), "ISMS_TRUSTED_PROXIES") {
			t.Errorf("%q: error %q does not name the variable", bad, err)
		}
	}
	_, err = parseTrustedProxies("10.0.0.1, 10.0.0.0/33")
	if err == nil || !strings.Contains(err.Error(), `"10.0.0.0/33"`) {
		t.Errorf("error should name the bad entry, got %v", err)
	}
}

// The real wiring: the function New() installs, behind a handler reading
// c.RealIP(). A forged header from an untrusted peer must not be believed.
func TestClientIPWiring(t *testing.T) {
	t.Setenv("ISMS_TRUSTED_PROXIES", "")
	t.Setenv("ISMS_TRUST_CLOUDFLARE", "")
	e := echo.New()
	if err := setClientIPExtractor(e); err != nil {
		t.Fatal(err)
	}
	e.GET("/ip", func(c echo.Context) error { return c.String(200, c.RealIP()) })

	get := func(remote string, hdr ...string) string {
		req := httptest.NewRequest("GET", "/ip", nil)
		req.RemoteAddr = remote
		for i := 0; i < len(hdr); i += 2 {
			req.Header.Add(hdr[i], hdr[i+1])
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if got := get("198.51.100.4:1000", "X-Forwarded-For", "203.0.113.7", "X-Real-Ip", "x", "Cf-Connecting-Ip", "203.0.113.8"); got != "198.51.100.4" {
		t.Errorf("untrusted peer with forged headers: RealIP = %q, want the peer", got)
	}
	if got := get("127.0.0.1:1000", "X-Forwarded-For", "203.0.113.7, 198.51.100.9"); got != "198.51.100.9" {
		t.Errorf("trusted proxy: RealIP = %q, want 198.51.100.9", got)
	}

	t.Setenv("ISMS_TRUSTED_PROXIES", "nope")
	if err := setClientIPExtractor(echo.New()); err == nil {
		t.Error("a bad ISMS_TRUSTED_PROXIES must be a startup error")
	}
}

// With the Cloudflare switch off, a Cf-Connecting-Ip from a trusted proxy is
// ignored; the operator is told once, with the peer only (the header value is
// client-controlled and must not reach the log).
func TestClientIPCloudflareHeaderWarning(t *testing.T) {
	var warned []string
	old := cloudflareHeaderWarn
	cloudflareHeaderWarn = func(peer netip.Addr) { warned = append(warned, peer.String()) }
	t.Cleanup(func() { cloudflareHeaderWarn = old })

	trusted, err := parseTrustedProxies("")
	if err != nil {
		t.Fatal(err)
	}
	run := func(cf bool, remote string, hdr ...string) string {
		warned = nil
		x := clientIPExtractor(trusted, cf)
		var got string
		for i := 0; i < 3; i++ {
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = remote
			for j := 0; j < len(hdr); j += 2 {
				req.Header.Add(hdr[j], hdr[j+1])
			}
			got = x(req)
		}
		return got
	}

	if got := run(false, "127.0.0.1:1000", "Cf-Connecting-Ip", "203.0.113.7", "X-Forwarded-For", "198.51.100.9"); got != "198.51.100.9" {
		t.Errorf("client IP = %q, want 198.51.100.9", got)
	}
	if len(warned) != 1 || warned[0] != "127.0.0.1" {
		t.Errorf("switch off, trusted peer, header present: warnings = %v, want exactly one for 127.0.0.1", warned)
	}

	for name, c := range map[string]struct {
		cf     bool
		remote string
		hdr    []string
	}{
		"switch on":      {true, "127.0.0.1:1000", []string{"Cf-Connecting-Ip", "203.0.113.7"}},
		"untrusted peer": {false, "198.51.100.4:1000", []string{"Cf-Connecting-Ip", "203.0.113.7"}},
		"no header":      {false, "127.0.0.1:1000", []string{"X-Forwarded-For", "198.51.100.9"}},
	} {
		run(c.cf, c.remote, c.hdr...)
		if len(warned) != 0 {
			t.Errorf("%s: warnings = %v, want none", name, warned)
		}
	}
}
