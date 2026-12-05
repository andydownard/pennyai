package main

import (
	"fmt"
	"net/http"
	"testing"
)

// BRN-11: POST /api/bug-report has a server-side rate limit (5 per user per
// hour) and stores one row when the same user sends the same text twice
// within ten minutes.

func brn11Report(server *Server, cookie *http.Cookie, text string) int {
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	return doRequest(server.handleBugReport, "POST", "/api/bug-report", map[string]string{"description": text}, cookies).Code
}

func brn11Rows(t *testing.T, server *Server, userID string) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM bug_reports WHERE user_id = ?", userID).Scan(&n); err != nil {
		t.Fatalf("count bug_reports: %v", err)
	}
	return n
}

func TestBugReport_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5550001001")
	for i := 0; i < 5; i++ {
		if code := brn11Report(server, cookie, fmt.Sprintf("Problem number %d", i)); code != http.StatusCreated {
			t.Fatalf("report %d: got %d, want 201", i, code)
		}
	}
	rr := doRequest(server.handleBugReport, "POST", "/api/bug-report", map[string]string{"description": "Problem number 6"}, []*http.Cookie{cookie})
	if body := parseJSON(rr); rr.Code != http.StatusTooManyRequests || body["error"] != "Too many reports. Try again later." {
		t.Errorf("sixth report: got %d %v, want 429 %q", rr.Code, body, "Too many reports. Try again later.")
	}
	if n := brn11Rows(t, server, userID); n != 5 {
		t.Errorf("bug_reports rows: got %d, want 5", n)
	}
}

func TestBugReport_SameTextTwiceStoresOneRow(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5550001002")
	for i := 0; i < 2; i++ {
		if code := brn11Report(server, cookie, "The list will not load"); code != http.StatusCreated {
			t.Fatalf("report %d: got %d, want 201", i, code)
		}
	}
	if n := brn11Rows(t, server, userID); n != 1 {
		t.Errorf("bug_reports rows: got %d, want 1", n)
	}
}

func TestBugReport_LimitIsPerUser(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := loginUser(t, server, "5550001003")
	cookieB, userB := loginUser(t, server, "5550001004")
	for i := 0; i < 6; i++ {
		brn11Report(server, cookieA, fmt.Sprintf("A report %d", i))
	}
	if code := brn11Report(server, cookieB, "B report"); code != http.StatusCreated {
		t.Errorf("user B after user A is limited: got %d, want 201", code)
	}
	if n := brn11Rows(t, server, userB); n != 1 {
		t.Errorf("user B rows: got %d, want 1", n)
	}
}

func TestBugReport_RequiresSession(t *testing.T) {
	server := newTestServer(t)
	if code := brn11Report(server, nil, "anonymous report"); code != http.StatusUnauthorized {
		t.Errorf("no cookie: got %d, want 401", code)
	}
}
