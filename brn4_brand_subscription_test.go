package main

// BRN-4: a brand cannot grant itself the premium tier through
// POST /brand/subscription. Premium is granted out of band only.

import (
	"net/http"
	"testing"
)

func brandTier(t *testing.T, server *Server, cookie *http.Cookie) string {
	t.Helper()
	rr := doRequest(server.handleBrandSubscription, "GET", "/brand/subscription", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET subscription: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	tier, _ := parseJSON(rr)["tier"].(string)
	return tier
}

func TestBrandSubscription_SelfUpgradeRefused(t *testing.T) {
	server := newTestServer(t)
	cookie, brandUserID := brandRegister(t, server, "brn4-self@brand.com", "password1234", "SelfCo")

	for i := 0; i < 2; i++ {
		rr := doRequest(server.handleBrandSubscription, "POST", "/brand/subscription",
			map[string]string{"tier": "premium"}, []*http.Cookie{cookie})
		if rr.Code != http.StatusForbidden {
			t.Fatalf("self-upgrade attempt %d: expected 403, got %d: %s", i+1, rr.Code, rr.Body.String())
		}
		if msg, _ := parseJSON(rr)["error"].(string); msg == "" {
			t.Errorf("expected an error message on 403")
		}
	}

	if got := brandTier(t, server, cookie); got != "free" {
		t.Errorf("tier after refused upgrade: got %q, want free", got)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_subscriptions WHERE brand_user_id = ? AND tier = 'premium'", brandUserID).Scan(&n)
	if n != 0 {
		t.Errorf("expected no premium row, got %d", n)
	}

	rr := doRequest(server.handleCategoryReport, "GET", "/brand/category-report/Dairy", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("category report: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	body := parseJSON(rr)
	if body["tier"] != "free" {
		t.Errorf("category report tier: got %v, want free", body["tier"])
	}
	if body["upgrade_prompt"] == nil {
		t.Error("category report should still carry the free-tier upgrade_prompt")
	}
	if body["top_decline_reasons"] != nil {
		t.Error("free tier must not include premium top_decline_reasons")
	}
}

func TestBrandSubscription_PremiumGrantedOutOfBand_Kept(t *testing.T) {
	server := newTestServer(t)
	cookie, brandUserID := brandRegister(t, server, "brn4-oob@brand.com", "password1234", "OobCo")
	if _, err := server.db.Exec("INSERT INTO brand_subscriptions (brand_user_id, tier) VALUES (?, 'premium')", brandUserID); err != nil {
		t.Fatalf("seed premium: %v", err)
	}

	// Posting premium while already premium is an idempotent no-op.
	for i := 0; i < 2; i++ {
		rr := doRequest(server.handleBrandSubscription, "POST", "/brand/subscription",
			map[string]string{"tier": "premium"}, []*http.Cookie{cookie})
		if rr.Code != http.StatusOK {
			t.Fatalf("premium no-op %d: expected 200, got %d: %s", i+1, rr.Code, rr.Body.String())
		}
		if got := parseJSON(rr)["tier"]; got != "premium" {
			t.Errorf("premium no-op %d: tier got %v, want premium", i+1, got)
		}
	}
	var rows int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_subscriptions WHERE brand_user_id = ?", brandUserID).Scan(&rows)
	if rows != 1 {
		t.Errorf("expected exactly 1 subscription row, got %d", rows)
	}

	// A brand may still downgrade itself.
	rr := doRequest(server.handleBrandSubscription, "POST", "/brand/subscription",
		map[string]string{"tier": "free"}, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("downgrade: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var tier string
	server.db.QueryRow("SELECT tier FROM brand_subscriptions WHERE brand_user_id = ?", brandUserID).Scan(&tier)
	if tier != "free" {
		t.Errorf("row tier after downgrade: got %q, want free", tier)
	}

	// Once free, premium cannot be taken back by the brand.
	rr = doRequest(server.handleBrandSubscription, "POST", "/brand/subscription",
		map[string]string{"tier": "premium"}, []*http.Cookie{cookie})
	if rr.Code != http.StatusForbidden {
		t.Errorf("re-upgrade after downgrade: expected 403, got %d", rr.Code)
	}
}

func TestBrandSubscription_RequiresSession(t *testing.T) {
	server := newTestServer(t)
	rr := doRequest(server.handleBrandSubscription, "POST", "/brand/subscription",
		map[string]string{"tier": "premium"}, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 without a brand session, got %d", rr.Code)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_subscriptions").Scan(&n)
	if n != 0 {
		t.Errorf("expected no subscription rows, got %d", n)
	}
}

func TestBrandSubscription_CannotChangeAnotherBrand(t *testing.T) {
	server := newTestServer(t)
	cookieA, brandA := brandRegister(t, server, "brn4-a@brand.com", "password1234", "ACo")
	_, brandB := brandRegister(t, server, "brn4-b@brand.com", "password1234", "BCo")
	if _, err := server.db.Exec("INSERT INTO brand_subscriptions (brand_user_id, tier) VALUES (?, 'premium')", brandB); err != nil {
		t.Fatalf("seed premium for B: %v", err)
	}

	// A's premium request is refused even though another brand is premium.
	rr := doRequest(server.handleBrandSubscription, "POST", "/brand/subscription",
		map[string]string{"tier": "premium"}, []*http.Cookie{cookieA})
	if rr.Code != http.StatusForbidden {
		t.Errorf("brand A premium: expected 403, got %d", rr.Code)
	}
	// A's downgrade touches only A.
	rr = doRequest(server.handleBrandSubscription, "POST", "/brand/subscription",
		map[string]string{"tier": "free"}, []*http.Cookie{cookieA})
	if rr.Code != http.StatusOK {
		t.Fatalf("brand A free: expected 200, got %d", rr.Code)
	}

	var tierB string
	server.db.QueryRow("SELECT tier FROM brand_subscriptions WHERE brand_user_id = ?", brandB).Scan(&tierB)
	if tierB != "premium" {
		t.Errorf("brand B's row changed: got %q, want premium", tierB)
	}
	var tierA string
	server.db.QueryRow("SELECT tier FROM brand_subscriptions WHERE brand_user_id = ?", brandA).Scan(&tierA)
	if tierA != "free" {
		t.Errorf("brand A's row: got %q, want free", tierA)
	}
}
