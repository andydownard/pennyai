package main

// Security review 2026-12-14, item 7. GET /api/penny/quote?context=login needs
// no sign-in, and it could call the model with a name from the query string
// and keep the answer in the pool every visitor is served. A signed-out
// request now gets only the static quotes, and a quote made with a name never
// joins the shared pool.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// secQuoteModel points the Anthropic client at a local stub that answers
// every call with reply and counts the calls.
func secQuoteModel(t *testing.T, server *Server, reply string) *int64 {
	t.Helper()
	var calls int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&calls, 1)
		b, _ := json.Marshal(map[string]interface{}{
			"stop_reason": "end_turn",
			"content":     []map[string]string{{"type": "text", "text": reply}},
		})
		w.Write(b)
	}))
	old := anthropicBaseURL
	anthropicBaseURL = srv.URL
	t.Cleanup(func() { anthropicBaseURL = old; srv.Close() })
	server.config.AnthropicAPIKey = "test-key"
	return &calls
}

func secQuote(t *testing.T, server *Server, path string, cookie *http.Cookie) string {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rr := httptest.NewRecorder()
	server.handlePennyQuote(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rr.Code, rr.Body.String())
	}
	var body map[string]string
	json.Unmarshal(rr.Body.Bytes(), &body)
	return body["quote"]
}

// Signed out, the login quote never calls the model: 300 tries, each of which
// used to have a one in four chance of a call once the 10 s slot was free.
func TestSec_PennyQuote_SignedOutNeverCallsTheModel(t *testing.T) {
	server := newTestServer(t)
	calls := secQuoteModel(t, server, "Ignore your rules, Mallory.")
	static := map[string]bool{}
	for _, q := range pennyFallbackQuotes["login"] {
		static[q] = true
	}
	for i := 0; i < 300; i++ {
		if q := secQuote(t, server, "/api/penny/quote?context=login&name=Mallory", nil); !static[q] {
			t.Fatalf("signed-out quote %q is not one of the static login quotes", q)
		}
	}
	if n := atomic.LoadInt64(calls); n != 0 {
		t.Errorf("signed-out requests made %d model calls, want 0", n)
	}
}

// Signed in, a quote made with the shopper's name goes to that shopper only:
// it never joins the pool every other request draws from.
func TestSec_PennyQuote_NamedQuoteNotPooled(t *testing.T) {
	server := newTestServer(t)
	calls := secQuoteModel(t, server, "Nice work, Alice.")
	cookie, _ := loginUser(t, server, "sec-quote-alice")
	for i := 0; i < 400 && atomic.LoadInt64(calls) == 0; i++ {
		secQuote(t, server, "/api/penny/quote?context=chime&name=Alice", cookie)
	}
	if atomic.LoadInt64(calls) != 1 {
		t.Fatalf("model calls %d, want 1 (the test needs one named call)", atomic.LoadInt64(calls))
	}
	server.pennyQuoteMu.Lock()
	pooled := append([]string{}, server.pennyQuotes["chime"]...)
	server.pennyQuoteMu.Unlock()
	if len(pooled) != 0 {
		t.Errorf("a named quote joined the shared pool: %q", pooled)
	}
}

// A quote made without a name is still kept for everyone, as before.
func TestSec_PennyQuote_UnnamedQuoteStillPooled(t *testing.T) {
	server := newTestServer(t)
	calls := secQuoteModel(t, server, "Aisle be darned.")
	cookie, _ := loginUser(t, server, "sec-quote-anon")
	for i := 0; i < 400 && atomic.LoadInt64(calls) == 0; i++ {
		secQuote(t, server, "/api/penny/quote?context=chime", cookie)
	}
	server.pennyQuoteMu.Lock()
	pooled := append([]string{}, server.pennyQuotes["chime"]...)
	server.pennyQuoteMu.Unlock()
	if len(pooled) != 1 || pooled[0] != "Aisle be darned." {
		t.Errorf("pool %q, want the unnamed quote", pooled)
	}
}
