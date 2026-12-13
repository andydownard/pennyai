package main

import (
	"net/http"
	"strings"
	"testing"
)

// PTS-8: Penny's welcome on join says "household", never "family".

func TestJoin_PennyMessageSaysHousehold(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := loginUser(t, server, "5552320001")
	cookieB, userB := loginUser(t, server, "5552320002")
	server.db.Exec("UPDATE users SET name = '' WHERE id = ?", userB)
	code := joinCode(t, server, cookieA)

	rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]string{"code": code}, []*http.Cookie{cookieB})
	if rr.Code != http.StatusOK {
		t.Fatalf("join: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	msg, _ := parseJSON(rr)["penny_message"].(string)
	if !strings.Contains(msg, "household") {
		t.Errorf("penny_message %q does not say household", msg)
	}
	if strings.Contains(strings.ToLower(msg), "family") {
		t.Errorf("penny_message %q says family", msg)
	}
}

func TestJoin_PennyMessageNamed(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := loginUser(t, server, "5552320003")
	cookieB, userB := loginUser(t, server, "5552320004")
	server.db.Exec("UPDATE users SET name = 'Sam' WHERE id = ?", userB)
	code := joinCode(t, server, cookieA)

	rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]string{"code": code}, []*http.Cookie{cookieB})
	if rr.Code != http.StatusOK {
		t.Fatalf("join: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if msg, _ := parseJSON(rr)["penny_message"].(string); msg != "Welcome aboard, Sam! You're all sharing one list now." {
		t.Errorf("penny_message: got %q", msg)
	}
}
