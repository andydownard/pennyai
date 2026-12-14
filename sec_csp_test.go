package main

// CSP framing (security review 2026-12-14, item 10). A host no service of ours
// serves could be taken by anyone; if it may frame the app, it can clickjack
// it with the shopper's Lax cookie (same site). penny.rallytasks.com, the deck
// hosts and localhost are not ours to trust, so no policy names them. The live
// pitch deck (vibeflourishing.com and its Railway host) may still frame /embed.

import (
	"net/http"
	"strings"
	"testing"
)

var secUntrustedHosts = []string{"penny.rallytasks.com", "localhost", "deck.groflo.io", "deck.thrift.ly"}

func TestCSP_NamesNoUnattachedHost(t *testing.T) {
	for _, env := range []map[string]string{
		{"CLERK_ENABLED": "", "CLERK_FRONTEND_API_ORIGIN": ""},
		{"CLERK_ENABLED": "1", "CLERK_FRONTEND_API_ORIGIN": "https://clerk.rallytasks.com"},
	} {
		for k, v := range env {
			t.Setenv(k, v)
		}
		for _, path := range []string{"/", "/api/list", "/brand/", "/embed", "/embed/list"} {
			csp := cspHeader(path)
			for _, host := range secUntrustedHosts {
				if strings.Contains(csp, host) {
					t.Errorf("CSP for %s (clerk %q) names %s: %s", path, env["CLERK_ENABLED"], host, csp)
				}
			}
		}
	}
	if !strings.Contains(cspHeader("/"), "frame-ancestors 'self';") {
		t.Errorf("the app may be framed only by itself: %s", cspHeader("/"))
	}
}

// The /embed CORS answer names only the pitch deck, whatever Origin asks.
func TestEmbed_CORSNamesOnlyThePitchDeck(t *testing.T) {
	server := newTestServer(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/embed", func(w http.ResponseWriter, r *http.Request) {})
	cases := map[string]string{
		"https://vibeflourishing.com": "https://vibeflourishing.com",
		"https://deck.groflo.io":      "https://vibeflourishing.com",
		"https://deck.thrift.ly":      "https://vibeflourishing.com",
		"https://localhost:5173":      "https://vibeflourishing.com",
	}
	for origin, want := range cases {
		rr := secServe(server, mux, "GET", "/embed", "", map[string]string{"Origin": origin}, nil)
		if got := rr.Header().Get("Access-Control-Allow-Origin"); got != want {
			t.Errorf("Origin %s: Access-Control-Allow-Origin %q, want %q", origin, got, want)
		}
		if csp := rr.Header().Get("Content-Security-Policy"); csp != cspHeader("/embed") {
			t.Errorf("embed CSP %q", csp)
		}
	}
}
