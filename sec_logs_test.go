package main

// Logs (security review 2026-12-14, item 11). A brand's email address never
// goes to the log, only its id. A capability code in a request path (a
// household invite, a share link, a referral) works for whoever holds it, so
// the request logs replace it with <code>.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// secRequest is a request to target as if sent to host.
func secRequest(method, target, host string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.Host = host
	return r
}

func TestLogPath_RedactsCodeSegments(t *testing.T) {
	cases := map[string]string{
		"/join/AbC123":                     "/join/<code>",
		"/shared/0123abcd":                 "/shared/<code>",
		"/api/shared/0123abcd":             "/api/shared/<code>",
		"/api/shared/0123abcd/copy":        "/api/shared/<code>/copy",
		"/api/shared/0123abcd/add-to-list": "/api/shared/<code>/add-to-list",
		"/r/ref42":                         "/r/<code>",
		"/join/":                           "/join/",
		"/api/list":                        "/api/list",
		"/brand/deals/7":                   "/brand/deals/7",
		"/api/settings/leave-household":    "/api/settings/leave-household",
		"/rewards":                         "/rewards",
		"/joinus":                          "/joinus",
		"/api/shared":                      "/api/shared",
	}
	for in, want := range cases {
		if got := logPath(in); got != want {
			t.Errorf("logPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// Requests whose path carries a code leave no code in the request logs: the
// request line, the response line, a panic, a cross-site refusal and a
// legacy-host redirect (which also drops the query).
func TestRequestLogs_CarryNoCodes(t *testing.T) {
	server := newTestServer(t)
	const code = "SECRETCODE123"
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/join/") && r.URL.Query().Get("boom") == "1" {
			panic("handler failed")
		}
	})
	out := captureLog(func() {
		for _, p := range []string{"/join/", "/shared/", "/api/shared/", "/r/"} {
			secServe(server, mux, "GET", p+code, "", nil, nil)
		}
		secServe(server, mux, "POST", "/api/shared/"+code+"/copy", "", nil, nil)
		secServe(server, mux, "POST", "/api/shared/"+code+"/copy", "",
			map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, nil)
		secServe(server, mux, "GET", "/join/"+code+"?boom=1", "", nil, nil)
	})
	// The legacy-host redirect: Host thrift.ly.
	out += captureLog(func() {
		r := secRequest("GET", "/join/"+code+"?token=TOKENSECRET", "thrift.ly")
		rr := httptest.NewRecorder()
		server.appHandler(mux).ServeHTTP(rr, r)
		if rr.Code != http.StatusMovedPermanently {
			t.Errorf("thrift.ly redirect: got %d", rr.Code)
		}
	})
	for _, secret := range []string{code, "TOKENSECRET"} {
		if strings.Contains(out, secret) {
			t.Errorf("log holds %s:\n%s", secret, out)
		}
	}
	for _, want := range []string{"[req] GET /join/<code>", "[res] GET /api/shared/<code>", "[panic] GET /join/<code>", "[csrf] refused POST /api/shared/<code>/copy", "[redirect] thrift.ly/join/<code>"} {
		if !strings.Contains(out, want) {
			t.Errorf("log has no %q line:\n%s", want, out)
		}
	}
}

// The sign-in checks log the path of a request they turn away, redacted too.
func TestAuthLogs_CarryNoCodes(t *testing.T) {
	server := newTestServer(t)
	const code = "SECRETCODE456"
	out := captureLog(func() {
		for _, cookie := range []*http.Cookie{nil, {Name: "session", Value: "stale-token"}} {
			r := secRequest("POST", "/api/shared/"+code+"/copy", "groflo.rallytasks.com")
			if cookie != nil {
				r.AddCookie(cookie)
			}
			server.requireSession(httptest.NewRecorder(), r)
		}
	})
	t.Setenv("CLERK_ENABLED", "1")
	out += captureLog(func() {
		r := secRequest("POST", "/api/shared/"+code+"/copy", "groflo.rallytasks.com")
		r.Header.Set("Authorization", "Bearer not-a-real-token")
		VerifyClerkRequest(r, nil)
	})
	if strings.Contains(out, code) {
		t.Errorf("auth log holds the share code:\n%s", out)
	}
	if !strings.Contains(out, "/api/shared/<code>/copy") {
		t.Errorf("auth log does not name the redacted path:\n%s", out)
	}
}

// Brand sign-up and sign-in log the brand's id, never its email address.
func TestBrandAuthLogs_CarryNoEmail(t *testing.T) {
	server := newTestServer(t)
	const email = "log-secret-brand@example.com"
	var id int
	out := captureLog(func() {
		_, id = brandRegister(t, server, email, "password1234", "Secret Co")
		rr := doRequest(server.handleBrandLogin, "POST", "/brand/login", map[string]string{"email": email, "password": "password1234"}, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("login: %d %s", rr.Code, rr.Body.String())
		}
	})
	if strings.Contains(out, "log-secret-brand") {
		t.Errorf("brand auth log holds the email:\n%s", out)
	}
	for _, want := range []string{fmt.Sprintf("brand user %d registered", id), fmt.Sprintf("brand user %d logged in", id)} {
		if !strings.Contains(out, want) {
			t.Errorf("log has no %q line:\n%s", want, out)
		}
	}
}

// The weekly recap logs the brand's id whether the send works or fails.
func TestBrandDigestLogs_CarryNoEmail(t *testing.T) {
	for _, status := range []int{http.StatusAccepted, http.StatusInternalServerError} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := newTestServer(t)
			server.config.SendGridAPIKey = "SG.test-key"
			sendGridStub(t, status, 0)
			email := fmt.Sprintf("digest-secret-%d@example.com", status)
			id := dueDigestBrand(t, server, email)
			out := captureLog(server.sendPendingBrandDigests)
			if strings.Contains(out, "digest-secret") {
				t.Errorf("digest log holds the email:\n%s", out)
			}
			if !strings.Contains(out, fmt.Sprintf("brand_user %d", id)) {
				t.Errorf("digest log does not name brand %d:\n%s", id, out)
			}
		})
	}
}
