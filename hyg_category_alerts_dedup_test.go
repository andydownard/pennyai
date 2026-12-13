package main

// HYG-4: processCategoryAlerts runs ten minutes after every boot and every 24
// hours. It used to INSERT every alert whose rolling-window condition held, so
// one lasting condition added a row per day and per deploy to the brand-portal
// and admin alert feeds. The insert is now conditional: an alert is skipped when
// one with the same (alert_type, brand, category_id) was raised in the last
// seven days.

import (
	"fmt"
	"strings"
	"testing"
)

const (
	hyg4DealID   = 4200
	hyg4Brand    = "RisingStar"
	hyg4Category = 1
)

func hyg4Exec(t *testing.T, server *Server, query string, args ...interface{}) {
	t.Helper()
	if _, err := server.db.Exec(query, args...); err != nil {
		t.Fatalf("fixture %q: %v", query, err)
	}
}

// hyg4SeedRisingStar makes one brand's acceptance rate jump from 20% to 70% with
// category 1's volume surging, which raises two alerts on every run: a
// rising_star alert for the brand and a category_heating alert (brand "") for
// the category.
func hyg4SeedRisingStar(t *testing.T, server *Server) {
	t.Helper()
	hyg4Exec(t, server, `INSERT INTO brand_deals (id, competitor_product, offer_brand, offer_product, discount_cents, status, category_id)
		VALUES (?, 'OldBrand Widget', ?, 'RisingStar Widget', 150, 'active', ?)`, hyg4DealID, hyg4Brand, hyg4Category)
	hyg4Exec(t, server, "INSERT INTO users (id, phone) VALUES ('hyg4-offeree', '5559400000')")

	// A user accepts a campaign at most once (idx_swap_events_one_accept), so an
	// acceptance rate is a figure across many users: every accept gets its own.
	accepter := func(n int) string {
		id := fmt.Sprintf("hyg4-accepter-%d", n)
		hyg4Exec(t, server, "INSERT INTO users (id, phone) VALUES (?, ?)", id, fmt.Sprintf("555941%04d", n))
		return id
	}
	event := func(user, action, age string) {
		hyg4Exec(t, server, "INSERT INTO swap_events (user_id, deal_id, action, created_at) VALUES (?, ?, ?, datetime('now', ?))",
			user, hyg4DealID, action, age)
	}

	// Prior period (8-30 days ago): 10 offered, 2 accepted = 20%.
	for i := 0; i < 10; i++ {
		event("hyg4-offeree", "offered", "-15 days")
	}
	for i := 0; i < 2; i++ {
		event(accepter(i), "accepted", "-15 days")
	}
	// Recent period (last 7 days): 10 offered, 7 accepted = 70%.
	for i := 0; i < 10; i++ {
		event("hyg4-offeree", "offered", "-2 days")
	}
	for i := 0; i < 7; i++ {
		event(accepter(100+i), "accepted", "-2 days")
	}
}

func hyg4AlertCount(t *testing.T, server *Server, where string, args ...interface{}) int {
	t.Helper()
	q := "SELECT COUNT(*) FROM category_alerts"
	if where != "" {
		q += " WHERE " + where
	}
	var n int
	if err := server.db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// hyg4PreAlert inserts an alert raised `age` ago (a datetime modifier such as
// "-8 days").
func hyg4PreAlert(t *testing.T, server *Server, alertType, brand string, categoryID int, age string) {
	t.Helper()
	hyg4Exec(t, server, `INSERT INTO category_alerts (alert_type, brand, category_id, severity, message, created_at)
		VALUES (?, ?, ?, 'high', 'pre-existing alert', datetime('now', ?))`, alertType, brand, categoryID, age)
}

// Idempotency and negative path: the job runs on every boot and every day, so a
// second run over the same data must add no rows.
func TestProcessCategoryAlerts_SecondRunAddsNoRows(t *testing.T) {
	server := newTestServer(t)
	hyg4SeedRisingStar(t, server)

	server.processCategoryAlerts()
	first := hyg4AlertCount(t, server, "")
	if first == 0 {
		t.Fatal("fixture raised no alert on the first run")
	}
	if n := hyg4AlertCount(t, server, "alert_type = 'rising_star' AND brand = ?", hyg4Brand); n != 1 {
		t.Fatalf("rising_star alerts after run 1 = %d, want 1", n)
	}
	if n := hyg4AlertCount(t, server, "alert_type = 'category_heating' AND brand = '' AND category_id = ?", hyg4Category); n != 1 {
		t.Fatalf("category_heating alerts after run 1 = %d, want 1", n)
	}

	server.processCategoryAlerts()
	if second := hyg4AlertCount(t, server, ""); second != first {
		t.Errorf("category_alerts rows after run 2 = %d, after run 1 = %d: a repeat run must add none", second, first)
	}
	server.processCategoryAlerts()
	if third := hyg4AlertCount(t, server, ""); third != first {
		t.Errorf("category_alerts rows after run 3 = %d, after run 1 = %d", third, first)
	}
}

// Guard, passes before and after: data_json is a JSONB column, and the
// conditional insert must still store the alert's data as a JSON object (not a
// JSON string, and not an error).
func TestProcessCategoryAlerts_DataJSONStoredAsObject(t *testing.T) {
	server := newTestServer(t)
	hyg4SeedRisingStar(t, server)

	server.processCategoryAlerts()

	var kind, delta, recent string
	err := server.db.QueryRow(`SELECT jsonb_typeof(data_json), COALESCE(data_json->>'delta', ''), COALESCE(data_json->>'recent_count', '')
		FROM category_alerts WHERE alert_type = 'rising_star' AND brand = ?`, hyg4Brand).Scan(&kind, &delta, &recent)
	if err != nil {
		t.Fatalf("reading rising_star data_json: %v", err)
	}
	if kind != "object" || delta != "0.500" || recent != "10" {
		t.Errorf("data_json: type %q, delta %q, recent_count %q; want object, 0.500, 10", kind, delta, recent)
	}
}

// Only rows actually inserted are counted in the log: a run that adds nothing
// must not claim it generated alerts.
func TestProcessCategoryAlerts_LogsOnlyInsertedRows(t *testing.T) {
	server := newTestServer(t)
	hyg4SeedRisingStar(t, server)

	first := captureLog(server.processCategoryAlerts)
	if !strings.Contains(first, "generated 2 category alerts") {
		t.Errorf("first run log = %q, want it to say it generated 2 category alerts", first)
	}
	second := captureLog(server.processCategoryAlerts)
	if strings.Contains(second, "generated") {
		t.Errorf("second run log = %q, want no claim of generated alerts (nothing was inserted)", second)
	}
}

// Positive: an alert older than the seven-day window does not block a new one.
func TestProcessCategoryAlerts_OldAlertDoesNotBlockNewOne(t *testing.T) {
	server := newTestServer(t)
	hyg4SeedRisingStar(t, server)
	hyg4PreAlert(t, server, "rising_star", hyg4Brand, hyg4Category, "-8 days")

	server.processCategoryAlerts()

	if n := hyg4AlertCount(t, server, "alert_type = 'rising_star' AND brand = ? AND category_id = ?", hyg4Brand, hyg4Category); n != 2 {
		t.Errorf("rising_star rows = %d, want 2 (the 8-day-old one and a new one)", n)
	}
	if n := hyg4AlertCount(t, server, "alert_type = 'rising_star' AND brand = ? AND created_at >= datetime('now', '-1 day')", hyg4Brand); n != 1 {
		t.Errorf("new rising_star rows from this run = %d, want 1", n)
	}
}

// The window edge: an alert raised under seven days ago blocks, one raised over
// seven days ago does not.
func TestProcessCategoryAlerts_WindowBoundary(t *testing.T) {
	for _, tc := range []struct {
		age      string
		wantRows int
	}{
		{"-1 day", 1},
		{"-6 days", 1},
		{"-8 days", 2},
		{"-30 days", 2},
	} {
		t.Run(tc.age, func(t *testing.T) {
			server := newTestServer(t)
			hyg4SeedRisingStar(t, server)
			hyg4PreAlert(t, server, "rising_star", hyg4Brand, hyg4Category, tc.age)

			server.processCategoryAlerts()

			if n := hyg4AlertCount(t, server, "alert_type = 'rising_star' AND brand = ?", hyg4Brand); n != tc.wantRows {
				t.Errorf("rising_star rows with a pre-existing alert %s old = %d, want %d", tc.age, n, tc.wantRows)
			}
		})
	}
}

// Negative for over-dedup: a recent alert for another brand does not suppress
// this brand's alert.
func TestProcessCategoryAlerts_DifferentBrandStillAlerts(t *testing.T) {
	server := newTestServer(t)
	hyg4SeedRisingStar(t, server)
	hyg4PreAlert(t, server, "rising_star", "OtherBrand", hyg4Category, "-1 day")

	server.processCategoryAlerts()

	if n := hyg4AlertCount(t, server, "alert_type = 'rising_star' AND brand = ?", hyg4Brand); n != 1 {
		t.Errorf("rising_star alerts for %s = %d, want 1 (another brand's alert must not block it)", hyg4Brand, n)
	}
	if n := hyg4AlertCount(t, server, "alert_type = 'rising_star' AND brand = 'OtherBrand'"); n != 1 {
		t.Errorf("OtherBrand alerts = %d, want 1 (untouched)", n)
	}
}

// The dedup key is all three of alert_type, brand and category_id: a recent
// alert that differs in any one of them does not block the new alert.
func TestProcessCategoryAlerts_KeyIsTypeBrandAndCategory(t *testing.T) {
	for _, tc := range []struct {
		name       string
		alertType  string
		brand      string
		categoryID int
	}{
		{"other type", "declining", hyg4Brand, hyg4Category},
		{"other category", "rising_star", hyg4Brand, 2},
		{"category alert is brandless", "rising_star", "", hyg4Category},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newTestServer(t)
			hyg4SeedRisingStar(t, server)
			hyg4PreAlert(t, server, tc.alertType, tc.brand, tc.categoryID, "-1 day")

			server.processCategoryAlerts()

			if n := hyg4AlertCount(t, server, "alert_type = 'rising_star' AND brand = ? AND category_id = ?", hyg4Brand, hyg4Category); n != 1 {
				t.Errorf("rising_star for %s/%d = %d, want 1 (a recent %s/%q/%d alert is a different key)",
					hyg4Brand, hyg4Category, n, tc.alertType, tc.brand, tc.categoryID)
			}
		})
	}
}

// A recent category_heating alert (brand "") blocks a repeat of itself and
// leaves the brand alert alone.
func TestProcessCategoryAlerts_CategoryHeatingDedupes(t *testing.T) {
	server := newTestServer(t)
	hyg4SeedRisingStar(t, server)
	hyg4PreAlert(t, server, "category_heating", "", hyg4Category, "-1 day")

	server.processCategoryAlerts()

	if n := hyg4AlertCount(t, server, "alert_type = 'category_heating' AND brand = '' AND category_id = ?", hyg4Category); n != 1 {
		t.Errorf("category_heating rows = %d, want 1 (the recent one blocks a repeat)", n)
	}
	if n := hyg4AlertCount(t, server, "alert_type = 'rising_star' AND brand = ?", hyg4Brand); n != 1 {
		t.Errorf("rising_star rows = %d, want 1 (a category alert does not block a brand alert)", n)
	}
}

// The same idempotency check on a production-shaped handle (plain pgx driver
// wrapped in PGDB, see newPlainPgxServer): the conditional insert must reach
// PostgreSQL converted by the wrapper alone.
func TestProcessCategoryAlerts_SecondRunAddsNoRows_PlainPgx(t *testing.T) {
	server := newPlainPgxServer(t)
	hyg4SeedRisingStar(t, server)

	server.processCategoryAlerts()
	first := hyg4AlertCount(t, server, "")
	if first != 2 {
		t.Fatalf("category_alerts rows after run 1 = %d, want 2 (rising_star and category_heating)", first)
	}
	server.processCategoryAlerts()
	if second := hyg4AlertCount(t, server, ""); second != first {
		t.Errorf("category_alerts rows after run 2 = %d, after run 1 = %d: a repeat run must add none", second, first)
	}
}
