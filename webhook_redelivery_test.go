package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// longEmailText is over the 100-character cachedParseItems limit, so every
// delivery that reaches the parser calls parseItems (no cache hit hides a
// second parse).
func longEmailText(tag string) string {
	return "Please add milk to the shopping list " + tag + strings.Repeat(" thanks", 15)
}

// countingMilkParser returns Milk x1 and counts its calls.
func countingMilkParser(calls *int32) func(string, string, []string) ([]ParsedItem, error) {
	return func(apiKey, text string, images []string) ([]ParsedItem, error) {
		atomic.AddInt32(calls, 1)
		return []ParsedItem{{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1}}, nil
	}
}

// milkQuantity sums the quantity of Milk rows on userID's list.
func milkQuantity(t *testing.T, server *Server, userID string) int {
	t.Helper()
	var q int
	if err := server.db.QueryRow("SELECT COALESCE(SUM(quantity), 0) FROM list_items WHERE user_id = ? AND LOWER(name) = 'milk'", userID).Scan(&q); err != nil {
		t.Fatalf("milk quantity: %v", err)
	}
	return q
}

// authedEmailFor is a well-formed, authenticated email from addr (on
// example.com) with the given text and optional Message-ID header.
func authedEmailFor(addr, text, messageID string) map[string]string {
	f := map[string]string{
		"from":     addr,
		"text":     text,
		"subject":  "groceries",
		"SPF":      "pass",
		"dkim":     "{@example.com : pass}",
		"envelope": `{"to":["penny@groflo.rallytasks.com"],"from":"` + addr + `"}`,
	}
	if messageID != "" {
		f["headers"] = "From: " + addr + "\nSubject: groceries\nMessage-ID: " + messageID + "\n"
	}
	return f
}

func mustPost200(t *testing.T, server *Server, fields map[string]string) {
	t.Helper()
	if rr := postInboundEmail(t, server, fields); rr.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rr.Code)
	}
}

func TestEmailWebhookRedelivery_SameMessageID_AddsOnce(t *testing.T) {
	server := newTestServer(t)
	userID := gateUser(t, server)
	var calls int32
	server.parseItems = countingMilkParser(&calls)

	f := authedEmailFor("bob@example.com", longEmailText("a"), "<abc@mail.example>")
	mustPost200(t, server, f)
	mustPost200(t, server, f)

	if q := milkQuantity(t, server, userID); q != 1 {
		t.Errorf("milk quantity: got %d want 1", q)
	}
	if c := atomic.LoadInt32(&calls); c != 1 {
		t.Errorf("parseItems calls: got %d want 1", c)
	}
}

func TestEmailWebhookRedelivery_Concurrent_AddsOnce(t *testing.T) {
	server := newTestServer(t)
	userID := gateUser(t, server)
	var calls int32
	server.parseItems = countingMilkParser(&calls)

	f := authedEmailFor("bob@example.com", longEmailText("b"), "<concurrent@mail.example>")
	hammer(t, 8, func(i int) {
		postInboundEmail(t, server, f)
	})

	if q := milkQuantity(t, server, userID); q != 1 {
		t.Errorf("milk quantity: got %d want 1", q)
	}
	if c := atomic.LoadInt32(&calls); c != 1 {
		t.Errorf("parseItems calls: got %d want 1", c)
	}
}

func TestEmailWebhookRedelivery_NoMessageID_SameBody_AddsOnce(t *testing.T) {
	server := newTestServer(t)
	userID := gateUser(t, server)
	var calls int32
	server.parseItems = countingMilkParser(&calls)

	f := authedEmailFor("bob@example.com", longEmailText("c"), "")
	mustPost200(t, server, f)
	mustPost200(t, server, f)

	if q := milkQuantity(t, server, userID); q != 1 {
		t.Errorf("milk quantity: got %d want 1", q)
	}
}

func TestEmailWebhookRedelivery_DifferentMessageID_AddsAgain(t *testing.T) {
	server := newTestServer(t)
	userID := gateUser(t, server)
	var calls int32
	server.parseItems = countingMilkParser(&calls)

	text := longEmailText("d")
	mustPost200(t, server, authedEmailFor("bob@example.com", text, "<one@mail.example>"))
	mustPost200(t, server, authedEmailFor("bob@example.com", text, "<two@mail.example>"))

	if q := milkQuantity(t, server, userID); q != 2 {
		t.Errorf("milk quantity: got %d want 2 (a second email still counts)", q)
	}
}

func TestEmailWebhookRedelivery_SameMessageIDOtherUser_NotBlocked(t *testing.T) {
	server := newTestServer(t)
	bobID := gateUser(t, server)
	_, aliceID := loginUser(t, server, "5550007002")
	if _, err := server.db.Exec("UPDATE users SET email = ? WHERE id = ?", "alice@example.com", aliceID); err != nil {
		t.Fatalf("set email: %v", err)
	}
	var calls int32
	server.parseItems = countingMilkParser(&calls)

	text := longEmailText("e")
	mustPost200(t, server, authedEmailFor("bob@example.com", text, "<shared@mail.example>"))
	mustPost200(t, server, authedEmailFor("alice@example.com", text, "<shared@mail.example>"))

	if q := milkQuantity(t, server, bobID); q < 1 {
		t.Errorf("Bob's milk: got %d want at least 1", q)
	}
	var aliceRows int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM inbound_emails WHERE user_id = ?", aliceID).Scan(&aliceRows); err != nil {
		t.Fatalf("count claims: %v", err)
	}
	if aliceRows != 1 {
		t.Errorf("Alice's claim rows: got %d want 1", aliceRows)
	}
	if c := atomic.LoadInt32(&calls); c != 2 {
		t.Errorf("parseItems calls: got %d want 2 (one per user)", c)
	}
}

func TestEmailWebhookRedelivery_ParseErrorReleasesClaim(t *testing.T) {
	server := newTestServer(t)
	userID := gateUser(t, server)
	var calls int32
	server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
		if atomic.AddInt32(&calls, 1) == 1 {
			return nil, errors.New("model unavailable")
		}
		return []ParsedItem{{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1}}, nil
	}

	f := authedEmailFor("bob@example.com", longEmailText("f"), "<retry@mail.example>")
	mustPost200(t, server, f)
	if q := milkQuantity(t, server, userID); q != 0 {
		t.Fatalf("milk after failed parse: got %d want 0", q)
	}
	mustPost200(t, server, f)
	mustPost200(t, server, f)

	if q := milkQuantity(t, server, userID); q != 1 {
		t.Errorf("milk quantity: got %d want 1", q)
	}
	if c := atomic.LoadInt32(&calls); c != 2 {
		t.Errorf("parseItems calls: got %d want 2", c)
	}
}

func TestEmailWebhook_RateLimitedPerUser(t *testing.T) {
	server := newTestServer(t)
	userID := gateUser(t, server)
	var calls int32
	server.parseItems = countingMilkParser(&calls)

	for i := 0; i < 21; i++ {
		mustPost200(t, server, authedEmailFor("bob@example.com", longEmailText(fmt.Sprintf("n%d", i)), fmt.Sprintf("<rl-%d@mail.example>", i)))
	}

	if c := atomic.LoadInt32(&calls); c != 20 {
		t.Errorf("parseItems calls: got %d want 20", c)
	}
	if q := milkQuantity(t, server, userID); q != 20 {
		t.Errorf("milk quantity: got %d want 20", q)
	}
	var claims int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM inbound_emails WHERE user_id = ?", userID).Scan(&claims); err != nil {
		t.Fatalf("count claims: %v", err)
	}
	if claims != 20 {
		t.Errorf("claim rows: got %d want 20 (a rate-limited email claims nothing)", claims)
	}
}

func TestEmailWebhook_RateLimitIsPerUser(t *testing.T) {
	server := newTestServer(t)
	gateUser(t, server)
	_, aliceID := loginUser(t, server, "5550007003")
	if _, err := server.db.Exec("UPDATE users SET email = ? WHERE id = ?", "alice@example.com", aliceID); err != nil {
		t.Fatalf("set email: %v", err)
	}
	var calls int32
	server.parseItems = countingMilkParser(&calls)

	for i := 0; i < 21; i++ {
		mustPost200(t, server, authedEmailFor("bob@example.com", longEmailText(fmt.Sprintf("b%d", i)), fmt.Sprintf("<bob-%d@mail.example>", i)))
	}
	mustPost200(t, server, authedEmailFor("alice@example.com", longEmailText("alice"), "<alice-1@mail.example>"))

	if q := milkQuantity(t, server, aliceID); q != 1 {
		t.Errorf("Alice's milk: got %d want 1 (Bob's limit must not block Alice)", q)
	}
}

func TestInboundMessageKey_Table(t *testing.T) {
	day1 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	day1Late := time.Date(2026, 12, 2, 23, 59, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 3, 0, 1, 0, 0, time.UTC)

	cases := []struct {
		name    string
		headers string
		want    string
	}{
		{"plain", "From: a@b.com\nMessage-ID: <abc@mail.example>\nSubject: x\n", "<abc@mail.example>"},
		{"mixed case name", "From: a@b.com\nmessage-id: <lower@mail.example>\n", "<lower@mail.example>"},
		{"CRLF", "From: a@b.com\r\nMessage-Id: <crlf@mail.example>\r\n", "<crlf@mail.example>"},
		{"folded", "From: a@b.com\nMessage-ID:\n <folded@mail.example>\nSubject: x\n", "<folded@mail.example>"},
		{"padded", "Message-ID:    <pad@mail.example>   \n", "<pad@mail.example>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := inboundMessageKey(c.headers, "a@b.com", "s", "t", day1); got != c.want {
				t.Errorf("got %q want %q", got, c.want)
			}
		})
	}

	// No Message-ID (absent, empty or unparseable headers) falls back to a hash.
	for _, h := range []string{"", "From: a@b.com\nSubject: x\n", "not a header block", "Message-ID:   \n"} {
		k := inboundMessageKey(h, "a@b.com", "s", "t", day1)
		if !strings.HasPrefix(k, "sha256:") || len(k) != len("sha256:")+64 {
			t.Errorf("headers %q: fallback key %q is not sha256:<hex>", h, k)
		}
	}

	a := inboundMessageKey("", "a@b.com", "s", "t", day1)
	if b := inboundMessageKey("", "a@b.com", "s", "t", day1Late); a != b {
		t.Errorf("same day keys differ: %q vs %q", a, b)
	}
	if b := inboundMessageKey("", "a@b.com", "s", "t", day2); a == b {
		t.Errorf("different day keys match: %q", a)
	}
	if b := inboundMessageKey("", "a@b.com", "s", "u", day1); a == b {
		t.Errorf("different text keys match: %q", a)
	}
	if b := inboundMessageKey("", "c@b.com", "s", "t", day1); a == b {
		t.Errorf("different sender keys match: %q", a)
	}
	// Field boundaries are unambiguous: moving text between fields changes the key.
	if inboundMessageKey("", "a", "bc", "d", day1) == inboundMessageKey("", "ab", "c", "d", day1) {
		t.Errorf("field boundary collision")
	}
	// A non-UTC clock gives the same key as the same instant in UTC.
	est := time.FixedZone("EST", -5*3600)
	if inboundMessageKey("", "a@b.com", "s", "t", day1Late.In(est)) != a {
		t.Errorf("key depends on the clock's time zone")
	}
}

func TestInitDB_InboundEmailsTableIdempotent(t *testing.T) {
	raw, _ := openTestDB(t)
	if err := initDB(raw); err != nil {
		t.Fatalf("first initDB: %v", err)
	}
	if err := initDB(raw); err != nil {
		t.Fatalf("second initDB: %v", err)
	}
	var exists bool
	if err := raw.QueryRow("SELECT to_regclass('public.inbound_emails') IS NOT NULL").Scan(&exists); err != nil {
		t.Fatalf("lookup table: %v", err)
	}
	if !exists {
		t.Fatal("inbound_emails table missing after initDB")
	}
}
