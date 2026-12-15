// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The console's server carries every timeout and the header limit; none of them may be left at
// Go's zero (off) or default.
func TestWebServerTimeouts(t *testing.T) {
	srv := newWebServer(http.NewServeMux())
	for name, d := range map[string]time.Duration{
		"ReadHeaderTimeout": srv.ReadHeaderTimeout, "ReadTimeout": srv.ReadTimeout,
		"WriteTimeout": srv.WriteTimeout, "IdleTimeout": srv.IdleTimeout,
	} {
		if d <= 0 {
			t.Errorf("%s is not set", name)
		}
	}
	if srv.ReadHeaderTimeout != 10*time.Second || srv.ReadTimeout != 30*time.Second ||
		srv.WriteTimeout != 90*time.Second || srv.IdleTimeout != 120*time.Second {
		t.Errorf("timeouts = %v / %v / %v / %v", srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout)
	}
	if srv.MaxHeaderBytes != 32<<10 {
		t.Errorf("MaxHeaderBytes = %d, want 32 KiB", srv.MaxHeaderBytes)
	}
	// WriteTimeout must cover the slowest legitimate rpc (`region`: 37 s) with margin.
	if srv.WriteTimeout <= 45*time.Second {
		t.Errorf("WriteTimeout %v cuts the slowest rpc", srv.WriteTimeout)
	}
}

// MaxHeaderBytes is enforced on the wire: a 40 KiB header line is refused before any handler
// runs, a normal request goes through.
func TestWebServerRefusesOversizedHeaders(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := newWebServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }))
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	get := func(header string) string {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = c.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n" + header + "\r\n\r\n"))
		line, err := bufio.NewReader(c).ReadString('\n')
		if err != nil {
			t.Fatalf("no answer: %v", err)
		}
		return line
	}
	if got := get("X-Normal: 1"); !strings.Contains(got, "200") {
		t.Fatalf("a normal request: %q", strings.TrimSpace(got))
	}
	if got := get("X-Big: " + strings.Repeat("a", 40<<10)); !strings.Contains(got, "431") {
		t.Fatalf("a 40 KiB header line: %q, want 431", strings.TrimSpace(got))
	}
}

// fakeClock is the limiter's clock; the tests move it instead of sleeping.
type fakeClock struct{ now time.Time }

func newLimitedClock() (*loginLimiter, *fakeClock) {
	c := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	l := newLoginLimiter()
	l.now = func() time.Time { return c.now }
	return l, c
}

// Five attempts per address at once, then one every two seconds - for each address on its own.
func TestLoginLimiterPerAddress(t *testing.T) {
	l, clock := newLimitedClock()
	for i := 0; i < 5; i++ {
		if !l.allow("192.168.1.10") {
			t.Fatalf("attempt %d refused, want the burst of 5", i+1)
		}
	}
	if l.allow("192.168.1.10") {
		t.Fatal("the 6th attempt within the burst was allowed")
	}
	clock.now = clock.now.Add(2 * time.Second)
	if !l.allow("192.168.1.10") {
		t.Fatal("after 2 s the refilled token was refused")
	}
	if l.allow("192.168.1.10") {
		t.Fatal("a second attempt after one token refilled was allowed")
	}
	clock.now = clock.now.Add(time.Hour)
	for i := 0; i < 5; i++ {
		if !l.allow("192.168.1.10") {
			t.Fatalf("after an hour attempt %d was refused, want the full burst", i+1)
		}
	}
	// Another address has its own bucket and is not affected by the first one's exhaustion.
	for i := 0; i < 5; i++ {
		if !l.allow("192.168.1.11") {
			t.Fatalf("other address: attempt %d refused", i+1)
		}
	}
	if l.allow("192.168.1.11") {
		t.Fatal("other address: the 6th attempt was allowed")
	}
}

// Many addresses at once are bounded by the global bucket, whatever their own buckets say.
func TestLoginLimiterGlobalCap(t *testing.T) {
	l, clock := newLimitedClock()
	l.gBurst, l.gPerSec = 7, 2
	for i := 0; i < 5; i++ {
		if !l.allow("10.0.0.1") {
			t.Fatalf("10.0.0.1 attempt %d refused", i+1)
		}
	}
	for i := 0; i < 2; i++ {
		if !l.allow("10.0.0.2") {
			t.Fatalf("10.0.0.2 attempt %d refused", i+1)
		}
	}
	for _, ip := range []string{"10.0.0.2", "10.0.0.3", "10.0.0.1"} {
		if l.allow(ip) {
			t.Fatalf("%s was allowed with the global bucket empty", ip)
		}
	}
	clock.now = clock.now.Add(time.Second) // two global tokens per second
	for _, ip := range []string{"10.0.0.3", "10.0.0.4"} {
		if !l.allow(ip) {
			t.Fatalf("%s was refused after the global bucket refilled", ip)
		}
	}
	if l.allow("10.0.0.5") {
		t.Fatal("a third address was allowed after one second refilled two tokens")
	}
}

// An attempt refused by its own bucket does not spend a global token.
func TestLoginLimiterGivesBackTheGlobalToken(t *testing.T) {
	l, _ := newLimitedClock()
	l.gBurst = 6
	for i := 0; i < 5; i++ {
		if !l.allow("10.0.0.1") {
			t.Fatalf("attempt %d refused", i+1)
		}
	}
	if l.allow("10.0.0.1") {
		t.Fatal("the 6th attempt of the address was allowed")
	}
	if !l.allow("10.0.0.2") {
		t.Fatal("the refused attempt of 10.0.0.1 spent the last global token")
	}
}

// The address table stays bounded: refilled addresses are forgotten, a flood of addresses
// beyond the table waits rather than growing it.
func TestLoginLimiterKeepsItsTableBounded(t *testing.T) {
	l, clock := newLimitedClock()
	l.maxIPs = 3
	for _, ip := range []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"} {
		if !l.allow(ip) {
			t.Fatalf("%s refused", ip)
		}
	}
	if l.allow("10.0.0.4") {
		t.Fatal("a 4th address was tracked beyond maxIPs")
	}
	if len(l.perIP) != 3 {
		t.Fatalf("%d addresses tracked, want 3", len(l.perIP))
	}
	// Nothing refilled yet: the table cannot shrink, the new address still waits.
	clock.now = clock.now.Add(time.Second)
	if l.allow("10.0.0.4") {
		t.Fatal("a 4th address was admitted while no bucket had refilled")
	}
	clock.now = clock.now.Add(time.Hour)
	if !l.allow("10.0.0.4") {
		t.Fatal("a 4th address was refused after the others refilled")
	}
	if len(l.perIP) != 1 {
		t.Fatalf("%d addresses tracked after pruning, want 1", len(l.perIP))
	}
}

// useLanTable gives webAllowed a router with one LAN address and a WAN-side default route.
func useLanTable(t *testing.T) {
	t.Helper()
	webNet.Lock()
	oldI, oldA, oldR := webNet.ifaces, webNet.addrs, webNet.routes
	webNet.ifaces = func() ([]net.Interface, error) {
		return []net.Interface{{Index: 1, Name: "br-lan", Flags: net.FlagUp}}, nil
	}
	webNet.addrs = func(*net.Interface) ([]net.Addr, error) {
		return []net.Addr{addrOf("192.168.50.1/24")}, nil
	}
	webNet.routes = func() []string { return []string{"eth0"} }
	webNet.at = time.Time{}
	webNet.Unlock()
	t.Cleanup(func() {
		webNet.Lock()
		webNet.ifaces, webNet.addrs, webNet.routes, webNet.at = oldI, oldA, oldR, time.Time{}
		webNet.Unlock()
	})
}

// fromLAN is a request of a LAN browser, arriving on the LAN address.
func fromLAN(r *http.Request, ip string) *http.Request {
	r.RemoteAddr = ip + ":40000"
	return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey,
		&net.TCPAddr{IP: net.ParseIP("192.168.50.1"), Port: 7788}))
}

// /login and /?key= are the two places the access key is compared; both go through the limiter,
// per address.
func TestWebLoginThrottlesGuesses(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	useLanTable(t)
	old := webLoginLimiter
	webLoginLimiter = newLoginLimiter()
	webLoginLimiter.burst = 2
	t.Cleanup(func() { webLoginLimiter = old })

	post := func(ip, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"key":"`+key+`"}`))
		r.Header.Set("X-Requested-With", webHeaderRequest)
		w := httptest.NewRecorder()
		webLogin(w, fromLAN(r, ip))
		return w
	}
	for i := 0; i < 2; i++ {
		if w := post("192.168.50.20", "wrong"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":false`) {
			t.Fatalf("wrong key, attempt %d: %d %s", i+1, w.Code, w.Body.String())
		}
	}
	w := post("192.168.50.20", "wrong")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), "尝试次数过多") {
		t.Fatalf("third attempt: %d %q", w.Code, w.Body.String())
	}
	if w := post("192.168.50.21", "wrong"); w.Code != http.StatusOK {
		t.Fatalf("another address: %d, want its own burst", w.Code)
	}
	// The key in the URL (the link `tailcoop status` prints) is checked against the same limit.
	for i := 0; i < 2; i++ {
		r := fromLAN(httptest.NewRequest(http.MethodGet, "/?key=wrong", nil), "192.168.50.22")
		w := httptest.NewRecorder()
		webIndex(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("?key= attempt %d: %d", i+1, w.Code)
		}
	}
	r := fromLAN(httptest.NewRequest(http.MethodGet, "/?key=wrong", nil), "192.168.50.22")
	w = httptest.NewRecorder()
	webIndex(w, r)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("?key= third attempt: %d, want 429", w.Code)
	}
	// A page load without a key is not a login attempt and is never throttled.
	for i := 0; i < 5; i++ {
		r := fromLAN(httptest.NewRequest(http.MethodGet, "/", nil), "192.168.50.22")
		w = httptest.NewRecorder()
		webIndex(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("plain page load %d: %d", i+1, w.Code)
		}
	}
}
