package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
)

// The Go suite must never reach a real external host (SendGrid, Stripe,
// Anthropic, Gemini, OpenAI, Google Places, Logo.dev, BlueCart, ...). A real
// request would send a fake key to a live API at best, and a real message at
// worst. egressGuard wraps http.DefaultTransport for the whole run: requests
// to loopback hosts (httptest servers) pass through, every other request
// fails at once without touching the network and is recorded, and TestMain
// fails the run if any were recorded.
//
// Every client in the app that leaves Transport nil, plus http.DefaultClient
// and sendGridHTTPClient (via defaultClientTransport), ends at
// http.DefaultTransport, so this covers them all. The AI provider base URLs
// are also pointed at a closed local port for the whole run (the init in
// hyg_ai_fallback_policy_test.go), because newTestServer configures an
// Anthropic key and some paths call Anthropic on their own (the random Penny
// quote, the async enhanced receipt pass). Tests that stub
// http.DefaultClient.Transport or http.DefaultTransport keep working: the stub
// replaces the guard for the length of that test and restores it after.
//
// Every new HTTP client must go through http.DefaultTransport (leave Transport nil); egress_transport_scan_test.go fails the suite otherwise.

type egressGuard struct {
	next http.RoundTripper

	mu      sync.Mutex
	blocked map[string]int
}

var testEgressGuard *egressGuard

func init() {
	testEgressGuard = &egressGuard{next: http.DefaultTransport, blocked: map[string]int{}}
	http.DefaultTransport = testEgressGuard
}

// isLoopbackHost reports whether host (no port) names this machine.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (g *egressGuard) RoundTrip(r *http.Request) (*http.Response, error) {
	if isLoopbackHost(r.URL.Hostname()) {
		return g.next.RoundTrip(r)
	}
	key := r.Method + " " + r.URL.Scheme + "://" + r.URL.Host + r.URL.Path
	g.mu.Lock()
	g.blocked[key]++
	g.mu.Unlock()
	// Printed at once so a -v run shows which test made the request.
	if g == testEgressGuard {
		fmt.Fprintf(os.Stderr, "test egress guard: BLOCKED %s\n", key)
	}
	if r.Body != nil {
		r.Body.Close()
	}
	return nil, fmt.Errorf("test egress guard: blocked request to non-loopback host %q", r.URL.Host)
}

// violations returns the blocked requests, sorted, one "N x METHOD URL" per line.
func (g *egressGuard) violations() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.blocked))
	for k, n := range g.blocked {
		out = append(out, fmt.Sprintf("%d x %s", n, k))
	}
	sort.Strings(out)
	return out
}
