package main

// Cross-site requests (security review 2026-12-14, item 2). The session
// cookie is SameSite=Lax, and every *.rallytasks.com app is the same site, so
// a page on another Rally app could post with the shopper's cookie. appHandler
// refuses an unsafe method (POST, PUT, PATCH, DELETE) whose Sec-Fetch-Site or
// Origin shows another origin, except on the webhook, signed-unsubscribe and
// Clerk exchange paths. A request with neither header (curl, a server, a test
// client) is not a browser request and passes.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// secServe sends one request through appHandler around mux.
func secServe(server *Server, mux http.Handler, method, target, body string, headers map[string]string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body)) // Host: example.com
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rr := httptest.NewRecorder()
	server.appHandler(mux).ServeHTTP(rr, req)
	return rr
}

// secHousemates puts two new users in one household and returns the second
// one's cookie and id, and the household.
func secHousemates(t *testing.T, server *Server, tag string) (*http.Cookie, string, int) {
	t.Helper()
	_, aliceID := loginUser(t, server, "csrf-alice-"+tag)
	bobCookie, bobID := loginUser(t, server, "csrf-bob-"+tag)
	hid := userHouseholdID(t, server, aliceID)
	moveToHousehold(t, server, bobID, hid)
	return bobCookie, bobID, hid
}

func secLeaveMux(server *Server) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/settings/leave-household", server.handleLeaveHousehold)
	mux.HandleFunc("/api/list", server.handleList)
	return mux
}

// The confirming test from the review, inverted: a text/plain POST from a
// sibling Rally app no longer removes the shopper from their household.
func TestCrossSite_SiblingAppCannotLeaveHousehold(t *testing.T) {
	server := newTestServer(t)
	mux := secLeaveMux(server)
	cases := map[string]map[string]string{
		"sec-fetch-site same-site": {"Origin": "https://some-other-app.rallytasks.com", "Sec-Fetch-Site": "same-site"},
		"sec-fetch-site cross-site": {"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"},
		"old browser, origin only":  {"Origin": "https://some-other-app.rallytasks.com"},
		"opaque origin":             {"Origin": "null"},
	}
	i := 0
	for name, headers := range cases {
		i++
		t.Run(name, func(t *testing.T) {
			cookie, bobID, hid := secHousemates(t, server, fmt.Sprint(i))
			h := map[string]string{"Content-Type": "text/plain"}
			for k, v := range headers {
				h[k] = v
			}
			rr := secServe(server, mux, "POST", "/api/settings/leave-household", "x=y", h, cookie)
			if rr.Code != http.StatusForbidden {
				t.Fatalf("cross-site leave: got %d %s, want 403", rr.Code, rr.Body.String())
			}
			if got := parseJSON(rr)["error"]; got != "Request refused." {
				t.Errorf("error %v, want %q", got, "Request refused.")
			}
			if userHouseholdID(t, server, bobID) != hid {
				t.Error("the refused request still removed the shopper from the household")
			}
		})
	}
}

// The app's own pages, and clients that are not browsers, still work.
func TestCrossSite_SameOriginAndNonBrowserRequestsPass(t *testing.T) {
	server := newTestServer(t)
	mux := secLeaveMux(server)
	cases := map[string]map[string]string{
		"sec-fetch-site same-origin": {"Sec-Fetch-Site": "same-origin", "Origin": "https://example.com"},
		"origin matches host":        {"Origin": "https://example.com"},
		"user typed it (none)":       {"Sec-Fetch-Site": "none"},
		"no browser headers":         {},
	}
	i := 0
	for name, headers := range cases {
		i++
		t.Run(name, func(t *testing.T) {
			cookie, bobID, hid := secHousemates(t, server, fmt.Sprint("ok", i))
			rr := secServe(server, mux, "POST", "/api/settings/leave-household", "", headers, cookie)
			if rr.Code != http.StatusOK {
				t.Fatalf("leave: got %d %s, want 200", rr.Code, rr.Body.String())
			}
			if userHouseholdID(t, server, bobID) == hid {
				t.Error("the shopper is still in the household")
			}
		})
	}
}

// GET, HEAD and OPTIONS change nothing, so they pass from anywhere.
func TestCrossSite_SafeMethodsPass(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "csrf-reader")
	rr := secServe(server, secLeaveMux(server), "GET", "/api/list", "",
		map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}, cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("cross-site GET /api/list: got %d %s, want 200", rr.Code, rr.Body.String())
	}
}

// Every unsafe method is refused before the handler runs.
func TestCrossSite_UnsafeMethodsRefusedBeforeTheHandler(t *testing.T) {
	server := newTestServer(t)
	reached := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/api/list/clear", func(w http.ResponseWriter, r *http.Request) { reached++ })
	mux.HandleFunc("/brand/deals/", func(w http.ResponseWriter, r *http.Request) { reached++ })
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		for _, path := range []string{"/api/list/clear?all=true", "/brand/deals/7"} {
			rr := secServe(server, mux, method, path, "", map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://other.rallytasks.com"}, nil)
			if rr.Code != http.StatusForbidden {
				t.Errorf("%s %s cross-site: got %d, want 403", method, path, rr.Code)
			}
		}
	}
	if reached != 0 {
		t.Errorf("a refused request reached its handler %d times", reached)
	}
}

// Webhooks, the signed unsubscribe link and the Bearer-only Clerk exchange
// are not the shopper's browser acting with its cookie, so the guard lets
// them through to their own checks.
func TestCrossSite_ExemptPathsReachTheirHandlers(t *testing.T) {
	server := newTestServer(t)
	reached := map[string]int{}
	mux := http.NewServeMux()
	for _, p := range []string{"/brand/stripe-webhook", "/api/email", "/brand/unsubscribe", "/auth/clerk/exchange", "/brand/register"} {
		p := p
		mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			reached[p]++
			w.WriteHeader(http.StatusAccepted)
		})
	}
	crossSite := map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}
	for _, target := range []string{"/brand/stripe-webhook", "/api/email?secret=s", "/brand/unsubscribe?b=1&s=sig", "/auth/clerk/exchange"} {
		rr := secServe(server, mux, "POST", target, "{}", crossSite, nil)
		if rr.Code != http.StatusAccepted {
			t.Errorf("POST %s cross-site: got %d %s, want it to reach its handler", target, rr.Code, rr.Body.String())
		}
	}
	// A path that is not exempt is still refused.
	if rr := secServe(server, mux, "POST", "/brand/register", "{}", crossSite, nil); rr.Code != http.StatusForbidden {
		t.Errorf("POST /brand/register cross-site: got %d, want 403", rr.Code)
	}
	if reached["/brand/register"] != 0 {
		t.Error("the refused register reached its handler")
	}
}

// A refused request is logged like any other, with its 403.
func TestCrossSite_RefusalIsLogged(t *testing.T) {
	server := newTestServer(t)
	cookie, _, _ := secHousemates(t, server, "log")
	out := captureLog(func() {
		secServe(server, secLeaveMux(server), "POST", "/api/settings/leave-household", "",
			map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, cookie)
	})
	if !strings.Contains(out, "[res] POST /api/settings/leave-household → 403") {
		t.Errorf("log has no 403 line for the refused request: %s", out)
	}
}
