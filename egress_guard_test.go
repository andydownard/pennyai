package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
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
// http.DefaultTransport, so this covers them all. Tests that stub
// http.DefaultClient.Transport or http.DefaultTransport keep working: the stub
// replaces the guard for the length of that test and restores it after.

type egressGuard struct {
	next http.RoundTripper

	mu      sync.Mutex
	blocked map[string]int
}

var testEgressGuard *egressGuard

// testAIOffline answers every request with 503. newTestServer configures an
// Anthropic key ("test-key"), so code paths that call Anthropic on their own
// (the random Penny quote, the async enhanced receipt pass) would otherwise
// reach the real API from any test that did not stub it. For the whole run
// the Anthropic and Gemini base URLs default to this local server; tests that
// need a specific answer still point them at their own stub and restore this
// default after.
var testAIOffline *httptest.Server

func init() {
	testEgressGuard = &egressGuard{next: http.DefaultTransport, blocked: map[string]int{}}
	http.DefaultTransport = testEgressGuard

	testAIOffline = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"error":"AI is offline in tests"}`))
	}))
	anthropicBaseURL = testAIOffline.URL
	geminiBaseURL = testAIOffline.URL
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
