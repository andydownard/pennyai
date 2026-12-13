package main

import (
	"net/http"
	"testing"
	"time"
)

func TestCleanExpiredBrandSessions_RemovesOnlyExpired(t *testing.T) {
	server := newTestServer(t)
	stale, _ := brandRegister(t, server, "stale-session@brand.com", "password1234", "StaleCo")
	live, _ := brandRegister(t, server, "live-session@brand.com", "password1234", "LiveCo")

	if _, err := server.db.Exec("UPDATE brand_sessions SET expires_at = ? WHERE token = ?",
		time.Now().UTC().Add(-time.Hour), stale.Value); err != nil {
		t.Fatal(err)
	}

	cleanExpiredBrandSessions(server.db)
	cleanExpiredBrandSessions(server.db) // idempotent

	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_sessions WHERE token IN (?, ?)", stale.Value, live.Value).Scan(&n)
	if n != 1 {
		t.Fatalf("brand_sessions rows = %d, want 1", n)
	}
	var token string
	server.db.QueryRow("SELECT token FROM brand_sessions WHERE token IN (?, ?)", stale.Value, live.Value).Scan(&token)
	if token != live.Value {
		t.Error("the live session was removed instead of the expired one")
	}
}

func TestCleanExpiredBrandSessions_LiveSessionStillAuthenticates(t *testing.T) {
	server := newTestServer(t)
	stale, _ := brandRegister(t, server, "stale-auth@brand.com", "password1234", "StaleAuthCo")
	live, _ := brandRegister(t, server, "live-auth@brand.com", "password1234", "LiveAuthCo")
	server.db.Exec("UPDATE brand_sessions SET expires_at = ? WHERE token = ?",
		time.Now().UTC().Add(-time.Hour), stale.Value)

	cleanExpiredBrandSessions(server.db)

	if rr := doRequest(server.handleBrandMe, "GET", "/brand/me", nil, []*http.Cookie{live}); rr.Code != http.StatusOK {
		t.Errorf("live brand session after cleanup: got %d, want 200", rr.Code)
	}
	if rr := doRequest(server.handleBrandMe, "GET", "/brand/me", nil, []*http.Cookie{stale}); rr.Code != http.StatusUnauthorized {
		t.Errorf("expired brand session: got %d, want 401", rr.Code)
	}
	if rr := doRequest(server.handleBrandMe, "GET", "/brand/me", nil, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("no brand session: got %d, want 401", rr.Code)
	}
}
