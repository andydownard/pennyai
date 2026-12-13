package main

import "testing"

// REB-11: the allergen hard filter matches plurals and common synonyms,
// ignores blank allergens, and fails closed when a deal's allergen notes are
// blank (default shipped; the owner decides whether blank notes should block).

func TestREB11_PluralAllergenBlocks(t *testing.T) {
	if !dealBlockedByAllergens([]string{"peanuts"}, "May contain peanut traces", "Granola", "Acme") {
		t.Error("allergen 'peanuts' vs notes 'May contain peanut traces': got offered, want blocked")
	}
}

func TestREB11_SynonymBlocks(t *testing.T) {
	if !dealBlockedByAllergens([]string{"dairy"}, "Contains milk", "Granola", "Acme") {
		t.Error("allergen 'dairy' vs notes 'Contains milk': got offered, want blocked")
	}
	if !dealBlockedByAllergens([]string{"tree nuts"}, "Made with almonds", "Granola", "Acme") {
		t.Error("allergen 'tree nuts' vs notes 'Made with almonds': got offered, want blocked")
	}
}

func TestREB11_BlankNotesFailClosed(t *testing.T) {
	if !dealBlockedByAllergens([]string{"soy"}, "", "Granola", "Acme") {
		t.Error("allergen 'soy' vs blank notes: got offered, want blocked (fail closed)")
	}
	if !dealBlockedByAllergens([]string{"soy"}, "   ", "Granola", "Acme") {
		t.Error("allergen 'soy' vs whitespace notes: got offered, want blocked (fail closed)")
	}
}

func TestREB11_EmptyAllergenIgnored(t *testing.T) {
	if dealBlockedByAllergens([]string{""}, "Contains wheat", "Granola", "Acme") {
		t.Error("allergen '' blocked a deal; an empty allergen must be ignored")
	}
	if dealBlockedByAllergens([]string{"  "}, "Contains wheat", "Granola", "Acme") {
		t.Error("allergen '  ' blocked a deal; a blank allergen must be ignored")
	}
}

func TestREB11_UnrelatedAllergenDoesNotBlock(t *testing.T) {
	if dealBlockedByAllergens([]string{"sesame"}, "Contains milk and wheat", "Granola", "Acme") {
		t.Error("allergen 'sesame' vs notes 'Contains milk and wheat': got blocked, want offered")
	}
}

func TestREB11_NoAllergensNeverBlocks(t *testing.T) {
	if dealBlockedByAllergens(nil, "", "Granola", "Acme") {
		t.Error("no allergens with blank notes: got blocked, want offered")
	}
}

func reb11PeanutDeal(t *testing.T, server *Server) {
	t.Helper()
	if _, err := server.db.Exec(`INSERT INTO brand_deals (id, competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, allergen_notes)
		VALUES (910, 'granola', 'Acme', 'Acme Granola', 150, 10000, 'active', 'may contain peanut traces')`); err != nil {
		t.Fatalf("insert deal: %v", err)
	}
}

func TestREB11_OfferPathUsesFilter(t *testing.T) {
	server := newTestServer(t)
	server.db.Exec("INSERT INTO users (id, penny_slider) VALUES ('user-1', 0)")
	server.db.Exec("UPDATE users SET penny_deals = 1") // Show sponsored deals on (raw test insert skips new-user init)
	server.db.Exec(`INSERT INTO user_dietary_profiles (user_id, allergens, diets) VALUES ('user-1', '["peanuts"]', '[]')`)
	reb11PeanutDeal(t, server)
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department, checked) VALUES (1, 'user-1', 'Granola', 'Pantry & Dry Goods', 0)")

	swap := server.checkDealsForItems("user-1", []ListItem{{ID: 1, Name: "Granola", Department: "Pantry & Dry Goods"}})
	if swap != nil && swap.DealID == 910 {
		t.Errorf("peanut-allergic user was offered deal 910 (notes 'may contain peanut traces')")
	}
}

func TestREB11_HouseholdMemberAllergenBlocks(t *testing.T) {
	server := newTestServer(t)
	server.db.Exec("INSERT INTO households (id) VALUES (1)")
	server.db.Exec("INSERT INTO users (id, penny_slider, household_id) VALUES ('user-1', 0, 1)")
	server.db.Exec("UPDATE users SET penny_deals = 1") // Show sponsored deals on (raw test insert skips new-user init)
	server.db.Exec("INSERT INTO users (id, penny_slider, household_id) VALUES ('user-2', 0, 1)")
	server.db.Exec("UPDATE users SET penny_deals = 1") // Show sponsored deals on (raw test insert skips new-user init)
	server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (1, 'user-1', 'owner')")
	server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (1, 'user-2', 'member')")
	// Only the other member declares the allergen.
	server.db.Exec(`INSERT INTO user_dietary_profiles (user_id, allergens, diets) VALUES ('user-2', '["peanuts"]', '[]')`)
	reb11PeanutDeal(t, server)
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department, checked) VALUES (1, 'user-1', 'Granola', 'Pantry & Dry Goods', 0)")

	swap := server.checkDealsForItems("user-1", []ListItem{{ID: 1, Name: "Granola", Department: "Pantry & Dry Goods"}})
	if swap != nil && swap.DealID == 910 {
		t.Errorf("household with a peanut-allergic member was offered deal 910")
	}

	// Guard: the deal is offered when nobody in the household declares the allergen.
	server.db.Exec("DELETE FROM user_dietary_profiles WHERE user_id = 'user-2'")
	swap = server.checkDealsForItems("user-1", []ListItem{{ID: 1, Name: "Granola", Department: "Pantry & Dry Goods"}})
	if swap == nil || swap.DealID != 910 {
		t.Errorf("household without allergens: want deal 910 offered, got %+v", swap)
	}
}
