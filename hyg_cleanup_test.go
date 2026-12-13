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

func TestPruneTimeLimiter_DropsStaleBrandLoginKeys(t *testing.T) {
	const staleKey, freshKey = "test-prune-stale-ip", "test-prune-fresh-ip"
	t.Cleanup(func() {
		brandLoginIPLimiter.Delete(staleKey)
		brandLoginIPLimiter.Delete(freshKey)
	})
	brandLoginIPLimiter.Store(staleKey, []time.Time{time.Now().Add(-11 * time.Minute)})
	brandLoginIPLimiter.Store(freshKey, []time.Time{time.Now()})

	pruneTimeLimiter(&brandLoginIPLimiter, 10*time.Minute)

	if _, ok := brandLoginIPLimiter.Load(staleKey); ok {
		t.Error("stale brand-login key survived the prune")
	}
	if _, ok := brandLoginIPLimiter.Load(freshKey); !ok {
		t.Error("fresh brand-login key was pruned")
	}
}

// The receipt limiters use the []time.Time shape (checkRateLimit), so the
// prune loop must use pruneTimeLimiter on them with their own windows.
func TestPruneTimeLimiter_ReceiptLimitersUseTimeShape(t *testing.T) {
	const key = "test-prune-receipt-key"
	t.Cleanup(func() {
		receiptDayLimiter.Delete(key)
		receiptWeekLimiter.Delete(key)
	})
	checkRateLimit(&receiptDayLimiter, key, 24*time.Hour, 3)
	checkRateLimit(&receiptWeekLimiter, key, 7*24*time.Hour, 10)
	pruneLimiters(newTestServer(t))
	if _, ok := receiptDayLimiter.Load(key); !ok {
		t.Error("fresh receipt day key was pruned")
	}
	receiptDayLimiter.Store(key, []time.Time{time.Now().Add(-25 * time.Hour)})
	receiptWeekLimiter.Store(key, []time.Time{time.Now().Add(-8 * 24 * time.Hour)})
	pruneLimiters(newTestServer(t))
	if _, ok := receiptDayLimiter.Load(key); ok {
		t.Error("stale receipt day key survived the prune")
	}
	if _, ok := receiptWeekLimiter.Load(key); ok {
		t.Error("stale receipt week key survived the prune")
	}
}
