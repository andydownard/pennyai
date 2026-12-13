package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Store Mode records the store the household is shopping at, so the trip
// snapshot (receipt lane, snapshotTrip) can read it: householdSelectedStore.

func TestHouseholdStore_SetAndRead(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552920001")
	var storeID int64
	if err := server.db.QueryRow("INSERT INTO stores (name, address) VALUES ('Kroger', '1 Main St') RETURNING id").Scan(&storeID); err != nil {
		t.Fatal(err)
	}

	rr := doRequest(server.handleHouseholdStore, "PUT", "/api/household/store", map[string]string{"store_name": "Kroger"}, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rr.Code, rr.Body.String())
	}
	name, id := householdSelectedStore(server.db, int64(opHousehold(t, server, userID)))
	if name != "Kroger" || id != storeID {
		t.Fatalf("selected store = %q/%d, want Kroger/%d", name, id, storeID)
	}
	// The same request again changes nothing.
	rr = doRequest(server.handleHouseholdStore, "PUT", "/api/household/store", map[string]string{"store_name": "Kroger"}, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("repeat status %d", rr.Code)
	}
}

func TestHouseholdStore_UnknownStoreHasNoID_EmptyClears(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552920002")
	doRequest(server.handleHouseholdStore, "PUT", "/api/household/store", map[string]string{"store_name": "Corner shop"}, []*http.Cookie{cookie})
	if name, id := householdSelectedStore(server.db, int64(opHousehold(t, server, userID))); name != "Corner shop" || id != 0 {
		t.Fatalf("got %q/%d", name, id)
	}
	doRequest(server.handleHouseholdStore, "PUT", "/api/household/store", map[string]string{"store_name": ""}, []*http.Cookie{cookie})
	if name, _ := householdSelectedStore(server.db, int64(opHousehold(t, server, userID))); name != "" {
		t.Fatalf("not cleared: %q", name)
	}
}

func TestHouseholdStore_OnlyTheCallersHousehold(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := loginUser(t, server, "5552920003")
	_, userB := loginUser(t, server, "5552920004")
	doRequest(server.handleHouseholdStore, "PUT", "/api/household/store", map[string]string{"store_name": "Aldi"}, []*http.Cookie{cookieA})
	if name, _ := householdSelectedStore(server.db, int64(opHousehold(t, server, userB))); name != "" {
		t.Fatalf("another household's store changed to %q", name)
	}
}

func TestHouseholdStore_Rejects(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552920005")
	if rr := doRequest(server.handleHouseholdStore, "PUT", "/api/household/store", map[string]string{"store_name": "x"}, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("no session: %d, want 401", rr.Code)
	}
	if rr := doRequest(server.handleHouseholdStore, "GET", "/api/household/store", nil, []*http.Cookie{cookie}); rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d, want 405", rr.Code)
	}
	long := strings.Repeat("s", maxStoreNameLen+1)
	if rr := doRequest(server.handleHouseholdStore, "PUT", "/api/household/store", map[string]string{"store_name": long}, []*http.Cookie{cookie}); rr.Code != http.StatusBadRequest {
		t.Errorf("too long: %d, want 400", rr.Code)
	}
	if name, _ := householdSelectedStore(server.db, int64(opHousehold(t, server, userID))); name != "" {
		t.Fatalf("a rejected request set %q", name)
	}
}

// Store Mode shows "Sponsored · Brand" on a row whose paid swap was accepted.
func TestListGet_SponsoredBrandOnAcceptedSwap(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552920007")
	swapped := createListItem(t, server.db, userID, "Peanut butter", "Pantry")
	plain := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	offered := createListItem(t, server.db, userID, "Oats", "Pantry")
	var dealID int64
	if err := server.db.QueryRow("INSERT INTO brand_deals (competitor_product, offer_brand, offer_product) VALUES ('Jif', 'Justin''s', 'Classic') RETURNING id").Scan(&dealID); err != nil {
		t.Fatal(err)
	}
	server.db.Exec("INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, ?, 'accepted')", userID, dealID, swapped)
	server.db.Exec("INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, ?, 'offered')", userID, dealID, offered)

	rr := doRequest(server.handleList, "GET", "/api/list", nil, []*http.Cookie{cookie})
	var items []ListItem
	if err := json.Unmarshal(rr.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := map[int]string{}
	for _, it := range items {
		got[it.ID] = it.SponsoredBrand
	}
	if got[int(swapped)] != "Justin's" || got[int(plain)] != "" || got[int(offered)] != "" {
		t.Fatalf("sponsored_brand = %v", got)
	}
}

func TestHouseholdStore_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552920006")
	for i := 0; i < storeSelectsPerMinute; i++ {
		checkRateLimitBucket(&server.parseLimiter, "household-store:"+userID, time.Minute, storeSelectsPerMinute)
	}
	rr := doRequest(server.handleHouseholdStore, "PUT", "/api/household/store", map[string]string{"store_name": "Kroger"}, []*http.Cookie{cookie})
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", rr.Code)
	}
}
