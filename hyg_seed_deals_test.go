package main

// HYG-1: initDB must not seed demo sponsored deals unless a local run opts in
// with SEED_DEMO_DEALS=1 (never on Railway), and a boot without the opt-in
// pauses, once, the demo rows an earlier boot seeded.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
)

// openEmptyTestDB creates a brand-new, empty database (no schema, no rows),
// dropped on cleanup. It uses the plain pgx driver, as production initDB does.
func openEmptyTestDB(t *testing.T) *sql.DB {
	t.Helper()
	adminURL := postgresTestURL()
	admin, err := sql.Open("pgx", adminURL)
	if err != nil {
		t.Fatalf("open admin: %v", err)
	}
	name := fmt.Sprintf("pennyai_test_empty_%d_%d", os.Getpid(), pgTestDBSeq.Add(1))
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		admin.Close()
		t.Fatalf("create empty database: %v", err)
	}
	dbURL, err := pgURLForDatabase(adminURL, name)
	if err != nil {
		admin.Close()
		t.Fatalf("db url: %v", err)
	}
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		admin.Close()
		t.Fatalf("open empty database: %v", err)
	}
	t.Cleanup(func() {
		db.Close()
		admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
		admin.Close()
	})
	return db
}

func countDeals(t *testing.T, db interface {
	QueryRow(string, ...interface{}) *sql.Row
}, where string) int {
	t.Helper()
	var n int
	q := "SELECT COUNT(*) FROM brand_deals"
	if where != "" {
		q += " WHERE " + where
	}
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func TestInitDB_DoesNotSeedDealsByDefault(t *testing.T) {
	t.Setenv("SEED_DEMO_DEALS", "")
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "")
	db := openEmptyTestDB(t)
	if err := initDB(db); err != nil {
		t.Fatalf("initDB: %v", err)
	}
	if n := countDeals(t, db, ""); n != 0 {
		t.Fatalf("brand_deals after initDB without SEED_DEMO_DEALS: got %d rows, want 0", n)
	}
}

func TestInitDB_SeedRefusedOnRailway(t *testing.T) {
	t.Setenv("SEED_DEMO_DEALS", "1")
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "production")
	db := openEmptyTestDB(t)
	if err := initDB(db); err != nil {
		t.Fatalf("initDB: %v", err)
	}
	if n := countDeals(t, db, ""); n != 0 {
		t.Fatalf("brand_deals after initDB on Railway with SEED_DEMO_DEALS=1: got %d rows, want 0", n)
	}
}

func TestInitDB_SeedsWhenOptedInLocally(t *testing.T) {
	t.Setenv("SEED_DEMO_DEALS", "1")
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "")
	db := openEmptyTestDB(t)
	if err := initDB(db); err != nil {
		t.Fatalf("initDB: %v", err)
	}
	if n := countDeals(t, db, "status = 'active'"); n != 8 {
		t.Fatalf("active brand_deals after opted-in local initDB: got %d, want 8", n)
	}
	// A second boot with the opt-in neither duplicates nor retires them.
	if err := initDB(db); err != nil {
		t.Fatalf("second initDB: %v", err)
	}
	if n := countDeals(t, db, "status = 'active'"); n != 8 {
		t.Fatalf("active brand_deals after second opted-in initDB: got %d, want 8", n)
	}
}

// A later boot without the opt-in (production after this fix) retires the
// rows an earlier boot seeded.
func TestInitDB_RetiresPreviouslySeededDealsWithoutOptIn(t *testing.T) {
	t.Setenv("SEED_DEMO_DEALS", "1")
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "")
	db := openEmptyTestDB(t)
	if err := initDB(db); err != nil {
		t.Fatalf("initDB: %v", err)
	}
	t.Setenv("SEED_DEMO_DEALS", "")
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "production")
	if err := initDB(db); err != nil {
		t.Fatalf("second initDB: %v", err)
	}
	if n := countDeals(t, db, "status = 'active'"); n != 0 {
		t.Fatalf("active demo deals after production boot: got %d, want 0", n)
	}
	if n := countDeals(t, db, "status = 'paused' AND demo_retired_at IS NOT NULL"); n != 8 {
		t.Fatalf("retired demo deals after production boot: got %d, want 8", n)
	}
}

func TestRetireSeededDemoDeals_PausesSeededRowsOnly(t *testing.T) {
	server := newTestServer(t)
	if n := countDeals(t, server.db, "status = 'active' AND brand_user_id IS NULL"); n != 8 {
		t.Fatalf("template should hold 8 active seeded deals, got %d", n)
	}

	// A brand-owned deal on the same pair as a seeded one must stay active.
	cookie, brandUserID := brandRegister(t, server, "retire-guard@brand.test", "password123!", "Real Jif Co")
	dealID := createTestDeal(t, server, cookie)
	if _, err := server.db.Exec("UPDATE brand_deals SET competitor_product = 'skippy', offer_brand = 'Jif' WHERE id = ?", dealID); err != nil {
		t.Fatalf("retarget brand deal: %v", err)
	}
	var owner sql.NullInt64
	server.db.QueryRow("SELECT brand_user_id FROM brand_deals WHERE id = ?", dealID).Scan(&owner)
	if !owner.Valid || int(owner.Int64) != brandUserID {
		t.Fatalf("brand deal owner: got %v want %d", owner, brandUserID)
	}

	// Ownerless active deals whose (competitor, offer brand) pair is not one
	// seedDeals uses must stay active. Admin-created real deals are ownerless,
	// so only the pair filter keeps them from being paused.
	ownerless := map[string][2]string{
		"unseeded pair": {"zz-real-competitor", "Real Brand"},
		"half match":    {"skippy", "Not Jif"},
	}
	ownerlessIDs := map[string]int{}
	for label, p := range ownerless {
		var id int
		if err := server.db.QueryRow(
			`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status)
			 VALUES (?, ?, 'Real Product', 100, 10000, 'active') RETURNING id`, p[0], p[1]).Scan(&id); err != nil {
			t.Fatalf("insert ownerless %s deal: %v", label, err)
		}
		ownerlessIDs[label] = id
	}

	n, err := retireSeededDemoDeals(server.db)
	if err != nil {
		t.Fatalf("retireSeededDemoDeals: %v", err)
	}
	if n != 8 {
		t.Errorf("rows retired: got %d want 8", n)
	}
	if got := countDeals(t, server.db, "brand_user_id IS NULL AND status = 'paused' AND demo_retired_at IS NOT NULL"); got != 8 {
		t.Errorf("seeded rows paused and stamped: got %d want 8", got)
	}
	var status string
	var stamped sql.NullString
	server.db.QueryRow("SELECT status, demo_retired_at FROM brand_deals WHERE id = ?", dealID).Scan(&status, &stamped)
	if status != "active" || stamped.Valid {
		t.Errorf("brand-owned deal changed: status=%q demo_retired_at=%v", status, stamped)
	}
	for label, id := range ownerlessIDs {
		var st string
		var stamp sql.NullString
		if err := server.db.QueryRow("SELECT status, demo_retired_at FROM brand_deals WHERE id = ?", id).Scan(&st, &stamp); err != nil {
			t.Fatalf("read ownerless %s deal: %v", label, err)
		}
		if st != "active" || stamp.Valid {
			t.Errorf("ownerless %s deal changed: status=%q demo_retired_at=%v", label, st, stamp)
		}
	}
	if got := countDeals(t, server.db, ""); got != 11 {
		t.Errorf("rows deleted by retire: got %d rows want 11", got)
	}
}

func TestRetireSeededDemoDeals_IsOneShot(t *testing.T) {
	server := newTestServer(t)
	if _, err := retireSeededDemoDeals(server.db); err != nil {
		t.Fatalf("first retire: %v", err)
	}
	// An admin reactivates one seeded deal.
	var id int
	if err := server.db.QueryRow("SELECT id FROM brand_deals WHERE competitor_product = 'skippy' AND offer_brand = 'Jif' AND brand_user_id IS NULL").Scan(&id); err != nil {
		t.Fatalf("find seeded deal: %v", err)
	}
	server.db.Exec("UPDATE brand_deals SET status = 'active' WHERE id = ?", id)

	n, err := retireSeededDemoDeals(server.db)
	if err != nil {
		t.Fatalf("second retire: %v", err)
	}
	if n != 0 {
		t.Errorf("second retire touched %d rows, want 0", n)
	}
	var status string
	server.db.QueryRow("SELECT status FROM brand_deals WHERE id = ?", id).Scan(&status)
	if status != "active" {
		t.Errorf("reactivated deal status after second retire: got %q want active", status)
	}
}

func TestRetiredDemoDeal_IsNotOffered(t *testing.T) {
	server := newTestServer(t)
	if _, err := retireSeededDemoDeals(server.db); err != nil {
		t.Fatalf("retire: %v", err)
	}

	server.db.Exec("INSERT INTO users (id, phone) VALUES ('user-retired-1', '5551239876')")
	token, _ := server.sessions.CreateSession("user-retired-1", "5551239876", "phone")
	cookies := []*http.Cookie{{Name: "session", Value: token}}

	server.parseCommand = func(apiKey, text string, items []ListItem, name, learningContext string) (*ParsedCommand, error) {
		return &ParsedCommand{
			Action:  "add",
			Items:   []ParsedItem{{Name: "Peanut Butter", Brand: "Skippy", Department: "Pantry & Dry Goods", Quantity: 1}},
			Message: "Added peanut butter!",
		}, nil
	}
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]string{"text": "skippy peanut butter"}, cookies)
	if rr.Code != 201 {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp ParseResponse
	json.NewDecoder(rr.Body).Decode(&resp)
	if resp.PendingSwap != nil {
		t.Fatalf("retired demo deal was offered: %+v", resp.PendingSwap)
	}
	var offered int
	server.db.QueryRow("SELECT COUNT(*) FROM swap_events WHERE action = 'offered'").Scan(&offered)
	if offered != 0 {
		t.Errorf("swap_events offered rows: got %d want 0", offered)
	}
}
