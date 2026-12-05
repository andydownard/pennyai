package main

import (
	"fmt"
	"net/http"
	"testing"
)

// HYG-9: the global and dietary brand defaults count distinct users, not
// brand_choices rows, and the 40% share is taken over every brand chosen for
// the category. One account cannot set the default other users get.

func insertBrandChoice(t *testing.T, server *Server, userID, category, brand string) {
	t.Helper()
	if _, err := server.db.Exec("INSERT INTO brand_choices (user_id, product_category, brand) VALUES (?, ?, ?)", userID, category, brand); err != nil {
		t.Fatalf("insert brand_choices: %v", err)
	}
}

func TestGlobalBrandDefault_OneUserManyRowsIsNotADefault(t *testing.T) {
	server := newTestServer(t)
	_, uid := loginUser(t, server, "5552720001")
	for i := 0; i < 5; i++ {
		insertBrandChoice(t, server, uid, "cola", "AcmeCola")
	}
	if brand, ok := getGlobalBrandDefault(server.db, "cola"); ok {
		t.Errorf("one user's five rows made a default: %q", brand)
	}
}

func TestGlobalBrandDefault_TwoUsersMakeADefault(t *testing.T) {
	server := newTestServer(t)
	_, u1 := loginUser(t, server, "5552720002")
	_, u2 := loginUser(t, server, "5552720003")
	insertBrandChoice(t, server, u1, "cola", "AcmeCola")
	insertBrandChoice(t, server, u2, "cola", "AcmeCola")
	brand, ok := getGlobalBrandDefault(server.db, "cola")
	if !ok || brand != "AcmeCola" {
		t.Errorf("got (%q, %v), want (AcmeCola, true)", brand, ok)
	}
}

func TestGlobalBrandDefault_ShareUsesAllBrands(t *testing.T) {
	server := newTestServer(t)
	for i := 0; i < 2; i++ {
		_, uid := loginUser(t, server, fmt.Sprintf("55527201%02d", i))
		insertBrandChoice(t, server, uid, "cola", "BrandA")
	}
	for i, b := range []string{"BrandB", "BrandC", "BrandD", "BrandE"} {
		_, uid := loginUser(t, server, fmt.Sprintf("55527202%02d", i))
		insertBrandChoice(t, server, uid, "cola", b)
	}
	// BrandA has 2 of 6 users (33%), below the 40% share.
	if brand, ok := getGlobalBrandDefault(server.db, "cola"); ok {
		t.Errorf("2/6 share made a default: %q", brand)
	}
}

func TestDietaryBrandDefault_OneUserManyRowsIsNotADefault(t *testing.T) {
	server := newTestServer(t)
	_, uid := loginUser(t, server, "5552720004")
	server.db.Exec(`INSERT INTO user_dietary_profiles (user_id, allergens, diets) VALUES (?, '[]', '["vegan"]') ON CONFLICT(user_id) DO UPDATE SET diets = excluded.diets`, uid)
	for i := 0; i < 5; i++ {
		insertBrandChoice(t, server, uid, "cola", "AcmeCola")
	}
	if brand, ok := getDietaryBrandDefault(server.db, "cola", []string{"vegan"}); ok {
		t.Errorf("one vegan user's five rows made a dietary default: %q", brand)
	}
	if brand, ok := getGlobalBrandDefault(server.db, "cola", []string{"vegan"}); ok {
		t.Errorf("one vegan user's five rows made a default: %q", brand)
	}
}

func TestDietaryBrandDefault_TwoUsersMakeADefault(t *testing.T) {
	server := newTestServer(t)
	for i := 0; i < 2; i++ {
		_, uid := loginUser(t, server, fmt.Sprintf("55527203%02d", i))
		server.db.Exec(`INSERT INTO user_dietary_profiles (user_id, allergens, diets) VALUES (?, '[]', '["vegan"]') ON CONFLICT(user_id) DO UPDATE SET diets = excluded.diets`, uid)
		insertBrandChoice(t, server, uid, "cola", "AcmeCola")
	}
	brand, ok := getDietaryBrandDefault(server.db, "cola", []string{"vegan"})
	if !ok || brand != "AcmeCola" {
		t.Errorf("got (%q, %v), want (AcmeCola, true)", brand, ok)
	}
}

func TestBrandResolve_RepeatedCallsDoNotChangeOtherUsersDefault(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552720005")
	_, userB := loginUser(t, server, "5552720006")
	itemID := createListItem(t, server.db, userA, "Cola", "Beverages")

	for i := 0; i < 3; i++ {
		rr := doRequest(server.handleBrandResolve, "POST", "/api/list/brand-resolve",
			map[string]interface{}{"item_id": itemID, "brand": "AcmeCola", "product_category": "cola"},
			[]*http.Cookie{cookieA})
		if rr.Code != http.StatusOK {
			t.Fatalf("brand-resolve %d: status %d, body=%s", i, rr.Code, rr.Body.String())
		}
	}
	if brand, ok := getGlobalBrandDefault(server.db, "cola", getUserDiets(server.db, userB)); ok {
		t.Errorf("user B got default %q from user A's repeated picks", brand)
	}
}
