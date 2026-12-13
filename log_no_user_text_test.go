package main

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

// B-R3: the email webhook and the text parser cap inbound text at 8000
// characters and never write user text to the log. Since the owner decision
// of 2026-12-05 (Panel B, Item 1) an email still over the cap after cleaning
// is processed up to the cap rather than dropped.

func TestEmailWebhook_OverCapText_ProcessesFirstPartAndLogsNoText(t *testing.T) {
	server := newTestServer(t)
	userID := gateUser(t, server)
	var calls int32
	var got string
	server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
		atomic.AddInt32(&calls, 1)
		got = text
		return []ParsedItem{{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1}}, nil
	}
	// 8001 runes, multibyte, so a byte count and a rune count disagree.
	secret := "SECRETOVERCAP"
	text := secret + strings.Repeat("é", maxParseTextChars+1-len(secret))
	var rr *httptest.ResponseRecorder
	out := captureLog(func() {
		rr = postInboundEmail(t, server, authedEmailFor("bob@example.com", text, "<cap1@mail.example>"))
	})
	if rr.Code != 200 {
		t.Fatalf("status: got %d want 200", rr.Code)
	}
	if c := atomic.LoadInt32(&calls); c != 1 {
		t.Errorf("parseItems calls: got %d want 1", c)
	}
	if n := utf8.RuneCountInString(got); n != maxParseTextChars {
		t.Errorf("parser got %d runes, want %d", n, maxParseTextChars)
	}
	if q := milkQuantity(t, server, userID); q != 1 {
		t.Errorf("milk quantity: got %d want 1", q)
	}
	var claims int
	server.db.QueryRow("SELECT COUNT(*) FROM inbound_emails WHERE user_id = ?", userID).Scan(&claims)
	if claims != 1 {
		t.Errorf("inbound_emails claims: got %d want 1", claims)
	}
	if strings.Contains(out, secret) {
		t.Errorf("log holds the email text: %s", out)
	}
}

func TestEmailWebhook_AtCapText_StillParsed(t *testing.T) {
	server := newTestServer(t)
	userID := gateUser(t, server)
	var calls int32
	server.parseItems = countingMilkParser(&calls)

	text := strings.Repeat("é", maxParseTextChars) // 8000 runes, 16000 bytes
	mustPost200(t, server, authedEmailFor("bob@example.com", text, "<cap2@mail.example>"))
	if c := atomic.LoadInt32(&calls); c != 1 {
		t.Errorf("parseItems calls: got %d want 1", c)
	}
	if q := milkQuantity(t, server, userID); q != 1 {
		t.Errorf("milk quantity: got %d want 1", q)
	}
}

func TestEmailWebhook_LogsNoEmailTextOrAddress(t *testing.T) {
	server := newTestServer(t)
	gateUser(t, server)
	var calls int32
	server.parseItems = countingMilkParser(&calls)
	secret := "SECRETEMAILBODY"
	out := captureLog(func() {
		mustPost200(t, server, authedEmailFor("bob@example.com", secret+" please add milk", "<log1@mail.example>"))
		// An unknown sender logs too.
		mustPost200(t, server, authedEmailFor("nobody@example.com", secret+" from a stranger", ""))
	})
	if strings.Contains(out, secret) {
		t.Errorf("log holds the email text: %s", out)
	}
	if strings.Contains(out, "bob@example.com") || strings.Contains(out, "nobody@example.com") {
		t.Errorf("log holds a sender address: %s", out)
	}
	if !strings.Contains(out, "[email]") {
		t.Errorf("expected [email] log lines, got: %s", out)
	}
}

func TestParse_LogsNoUserText(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552220001")
	var out string
	out = captureLog(func() {
		// Fast path, success.
		server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
			return []ParsedItem{{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1}}, nil
		}
		if rr := l28Post(server, cookie, l28Text("FASTOKSECRET"), ""); rr.Code != 201 {
			t.Fatalf("fast ok status %d: %s", rr.Code, rr.Body.String())
		}
		// Fast path fails, falls to the full path, which succeeds.
		server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
			return nil, fmt.Errorf("provider unavailable")
		}
		server.parseCommand = func(apiKey, text string, items []ListItem, name, lc string) (*ParsedCommand, error) {
			return &ParsedCommand{Action: "remove", Message: "ok"}, nil
		}
		l28Post(server, cookie, l28Text("FASTFAILSECRET"), "")
		// Full path directly.
		l28Post(server, cookie, l28Text("remove FULLPATHSECRET"), "")

	})
	for _, s := range []string{"FASTOKSECRET", "FASTFAILSECRET", "FULLPATHSECRET"} {
		if strings.Contains(out, s) {
			t.Errorf("log holds user text %q: %s", s, out)
		}
	}
	for _, want := range []string{"fast-path add", "fast-path failed", "full-path"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected a %q log line, got: %s", want, out)
		}
	}
}
