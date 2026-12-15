// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// The console's HTTP service: timeouts and the login rate limit.

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"
)

// Timeouts of the console's http.Server. Every handler answers within one rpc command, and the
// slowest ones are bounded: `region` is status (5 s control socket) + up (15 s) + status (5 s)
// + waiting for the first handshake (12 s) = 37 s, `usage` two requests to the account server
// of 15 s each. There is no SSE, no long poll and no upload (the handlers cap bodies at 4 KiB
// and 64 KiB), and the page polls every 3-10 s while a tab is open, so nothing a browser needs
// is cut here. What is cut: a client that sends its headers or body a byte at a time to pin a
// goroutine (ReadHeaderTimeout, ReadTimeout), one that never reads the answer (WriteTimeout),
// and keep-alive connections nobody uses any more (IdleTimeout).
const (
	webReadHeaderTimeout = 10 * time.Second // as before: a browser gets its headers out in milliseconds
	webReadTimeout       = 30 * time.Second // headers plus at most 64 KiB of JSON over a slow Wi-Fi link
	webWriteTimeout      = 90 * time.Second // the 37 s worst case of a legitimate rpc, with margin
	webIdleTimeout       = 120 * time.Second
	webMaxHeaderBytes    = 32 << 10 // cookie, Origin, X-Requested-With: Go's 1 MiB default is a per-connection buffer a router need not offer
)

// newWebServer is the console's server with the timeouts above.
func newWebServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: webReadHeaderTimeout,
		ReadTimeout:       webReadTimeout,
		WriteTimeout:      webWriteTimeout,
		IdleTimeout:       webIdleTimeout,
		MaxHeaderBytes:    webMaxHeaderBytes,
	}
}

// webJSONStatus is webJSON with a status code.
func webJSONStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// Login throttling. The access key is 128 random bits, so an online guess is hopeless; what a
// flood of /login and /?key= requests can still do is keep the router's only core busy and fill
// the log. A token bucket per source address (a burst, then one token per interval) with a
// global bucket on top bounds that for one client and for many at once. Everything is pure in a
// clock, so the tests move the clock instead of sleeping.
type tokenBucket struct {
	tokens float64
	at     time.Time // when the bucket was last refilled (zero: not used yet)
}

// take removes one token if the bucket holds one, refilling it first for the time passed.
func (b *tokenBucket) take(now time.Time, burst, perSec float64) bool {
	if b.at.IsZero() {
		b.tokens, b.at = burst, now
	} else if d := now.Sub(b.at); d > 0 {
		b.tokens = min(burst, b.tokens+float64(d)/float64(time.Second)*perSec)
		b.at = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// giveBack returns a token take() removed but the caller could not use.
func (b *tokenBucket) giveBack(burst float64) {
	b.tokens = min(burst, b.tokens+1)
}

type loginLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	perIP   map[string]*tokenBucket
	global  tokenBucket
	burst   float64 // tokens per address, then perSec per second
	perSec  float64
	gBurst  float64 // tokens across all addresses, then gPerSec per second
	gPerSec float64
	maxIPs  int // addresses tracked at once; refilled (idle) ones are dropped first
}

// newLoginLimiter: 5 attempts per address at once, then one every 2 s; 30 across the LAN at
// once, then 2 per second; 1024 addresses tracked.
func newLoginLimiter() *loginLimiter {
	return &loginLimiter{
		now: time.Now, perIP: map[string]*tokenBucket{},
		burst: 5, perSec: 0.5, gBurst: 30, gPerSec: 2, maxIPs: 1024,
	}
}

var webLoginLimiter = newLoginLimiter()

// allow consumes one login attempt for ip: false when the address, or the console as a whole,
// is over its rate. The caller answers 429 and does not look at the key.
func (l *loginLimiter) allow(ip string) bool {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.global.take(now, l.gBurst, l.gPerSec) {
		return false
	}
	b := l.perIP[ip]
	if b == nil {
		if len(l.perIP) >= l.maxIPs {
			l.pruneRefilled(now)
		}
		if len(l.perIP) >= l.maxIPs { // more addresses asking than tracked: new ones wait
			l.global.giveBack(l.gBurst)
			return false
		}
		b = &tokenBucket{}
		l.perIP[ip] = b
	}
	if !b.take(now, l.burst, l.perSec) {
		l.global.giveBack(l.gBurst) // the attempt was not made: the global token goes back
		return false
	}
	return true
}

// pruneRefilled forgets the addresses whose bucket is full again by now - indistinguishable
// from ones never seen - so the table does not grow with every address that ever asked.
func (l *loginLimiter) pruneRefilled(now time.Time) {
	for ip, b := range l.perIP {
		if elapsed := now.Sub(b.at); elapsed > 0 && b.tokens+float64(elapsed)/float64(time.Second)*l.perSec >= l.burst {
			delete(l.perIP, ip)
		}
	}
}

// webLoginAllowed is the limiter decision for a request, keyed by the peer address.
func webLoginAllowed(r *http.Request) bool {
	key := ""
	if ip := remoteIP(r); ip != nil {
		key = ip.String()
	}
	return webLoginLimiter.allow(key)
}

// tooManyAttempts answers 429 in the shape of a refused login (ok:false, error).
func tooManyAttempts(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "10")
	webJSONStatus(w, http.StatusTooManyRequests, failOut(errors.New(
		tr("尝试次数过多，请稍后再试", "Too many attempts, try again later"))))
}
