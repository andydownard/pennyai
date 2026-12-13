package main

// OPS-1: the admin dashboard and analytics must query through the PGDB wrapper.
//
// adminDB() used to return the embedded raw *sql.DB, so the `datetime('now', ?)`
// and `?` statements in handleAdminDashboard and handleAdminAnalytics skipped
// convertSQL. Production opens the plain pgx driver (server.go), where every
// windowed query then errored and the handler reported zeros. The ordinary test
// databases open through the pgx-testcompat driver, which converts SQL itself and
// so hid the fault. These tests build a production-shaped handle instead.

import (
	"database/sql"
	"math"
	"net/http"
	"testing"
)

// newPlainPgxServer returns a test server whose handle is shaped like
// production's: the plain pgx driver (no SQL conversion at the driver) wrapped
// in PGDB, over a cloned test database. Anything a handler sends to PostgreSQL
// without going through the wrapper reaches the server in the legacy dialect and
// fails here, as it does in production.
func newPlainPgxServer(t *testing.T) *Server {
	t.Helper()
	server := newTestServer(t)

	var name string
	if err := server.db.QueryRow("SELECT current_database()").Scan(&name); err != nil {
		t.Fatalf("current_database: %v", err)
	}
	dbURL, err := pgURLForDatabase(postgresTestURL(), name)
	if err != nil {
		t.Fatalf("database url: %v", err)
	}
	plain, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Fatalf("open plain pgx handle: %v", err)
	}
	plain.SetMaxOpenConns(10)
	// Registered after newTestServer's cleanup, so it runs first (cleanups run
	// last in, first out) and the cloned database can be dropped.
	t.Cleanup(func() { plain.Close() })

	pgdb := WrapPG(plain)
	server.db = pgdb
	server.sessions = NewSessionStore(pgdb)
	return server
}

// opsNativeCount runs a native PostgreSQL count on the handle's raw connection, so
// the expected value in a test never depends on the code under test.
func opsNativeCount(t *testing.T, server *Server, query string) int {
	t.Helper()
	var n int
	if err := server.db.DB.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func opsMustExec(t *testing.T, server *Server, query string, args ...interface{}) {
	t.Helper()
	if _, err := server.db.Exec(query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

// opsJSONInt reads a numeric JSON field as an int; -1 when absent or not a number.
func opsJSONInt(body map[string]interface{}, key string) int {
	f, ok := body[key].(float64)
	if !ok {
		return -1
	}
	return int(f)
}

func TestAdminDashboard_WorksOnPlainPgxDriver(t *testing.T) {
	server := newPlainPgxServer(t)
	adminCookie := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5550320001")

	// One user outside the window: created and last active 60 days ago.
	opsMustExec(t, server, "INSERT INTO users (id, phone, created_at, last_active) VALUES (?, ?, datetime('now', '-60 days'), datetime('now', '-60 days'))",
		"ops1-old-user", "5550320002")
	opsMustExec(t, server, "UPDATE users SET last_active = NOW() WHERE id = ?", userID)

	// A referral, an NPS answer and swap events inside the window, plus an old
	// NPS answer and an old offer that the 7-day window must leave out.
	opsMustExec(t, server, "INSERT INTO referrals (referrer_id, referred_id) VALUES (?, ?)", userID, "ops1-old-user")
	opsMustExec(t, server, "INSERT INTO nps_responses (user_id, score, comment) VALUES (?, 10, 'great')", userID)
	opsMustExec(t, server, "INSERT INTO nps_responses (user_id, score, comment, created_at) VALUES (?, 0, 'old', datetime('now', '-60 days'))", userID)
	var dealID int
	if err := server.db.QueryRow("SELECT id FROM brand_deals WHERE competitor_product = 'skippy'").Scan(&dealID); err != nil {
		t.Fatalf("seeded skippy deal: %v", err)
	}
	for _, action := range []string{"offered", "accepted", "declined"} {
		opsMustExec(t, server, "INSERT INTO swap_events (user_id, deal_id, action) VALUES (?, ?, ?)", userID, dealID, action)
	}
	opsMustExec(t, server, "INSERT INTO swap_events (user_id, deal_id, action, created_at) VALUES (?, ?, 'offered', datetime('now', '-60 days'))", userID, dealID)

	// Expected values come from native PostgreSQL on the same database.
	wantActive := opsNativeCount(t, server, "SELECT COUNT(DISTINCT id) FROM users WHERE last_active >= NOW() - INTERVAL '7 days'")
	wantNew := opsNativeCount(t, server, "SELECT COUNT(*) FROM users WHERE created_at >= NOW() - INTERVAL '7 days'")
	wantTotal := opsNativeCount(t, server, "SELECT COUNT(*) FROM users")
	if wantActive < 2 || wantNew < 2 || wantTotal <= wantNew {
		t.Fatalf("fixture: active=%d new=%d total=%d, want active>=2, new>=2, total>new (the 60-day-old user is outside the window)", wantActive, wantNew, wantTotal)
	}

	rr := doRequest(server.handleAdminDashboard, "GET", "/api/admin/dashboard?days=7", nil, []*http.Cookie{adminCookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("dashboard: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	body := parseJSON(rr)

	if got := opsJSONInt(body, "active_users"); got != wantActive {
		t.Errorf("active_users = %d, want %d (the windowed query must run through the wrapper)", got, wantActive)
	}
	if got := opsJSONInt(body, "new_users"); got != wantNew {
		t.Errorf("new_users = %d, want %d", got, wantNew)
	}
	if got := opsJSONInt(body, "total_users"); got != wantTotal {
		t.Errorf("total_users = %d, want %d", got, wantTotal)
	}
	if kf, _ := body["k_factor"].(float64); math.Abs(kf-1/float64(wantNew)) > 1e-9 {
		t.Errorf("k_factor = %v, want %v (1 referral in the window over %d new users)", body["k_factor"], 1/float64(wantNew), wantNew)
	}
	if got := opsJSONInt(body, "nps_total"); got != 1 {
		t.Errorf("nps_total = %d, want 1 (the old answer is outside the window)", got)
	}
	if got := opsJSONInt(body, "nps_promoters"); got != 1 {
		t.Errorf("nps_promoters = %d, want 1", got)
	}
	if responses, _ := body["nps_responses"].([]interface{}); len(responses) != 1 {
		t.Errorf("nps_responses has %d rows, want 1", len(responses))
	}
	if got := opsJSONInt(body, "swap_offered"); got != 1 {
		t.Errorf("swap_offered = %d, want 1 (the old offer is outside the window)", got)
	}
	if got := opsJSONInt(body, "swap_accepted"); got != 1 {
		t.Errorf("swap_accepted = %d, want 1", got)
	}
	if got := opsJSONInt(body, "swap_declined"); got != 1 {
		t.Errorf("swap_declined = %d, want 1", got)
	}
}

func TestAdminAnalytics_WorksOnPlainPgxDriver(t *testing.T) {
	server := newPlainPgxServer(t)
	adminCookie := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5550320003")

	itemID := createListItem(t, server.db, userID, "milk", "Dairy")
	opsMustExec(t, server, "INSERT INTO item_modifications (item_id, user_id, action, detail, source) VALUES (?, ?, 'added', '', 'web')", itemID, userID)
	opsMustExec(t, server, "INSERT INTO item_modifications (item_id, user_id, action, detail, source) VALUES (?, ?, 'removed', '', 'web')", itemID, userID)
	// Outside a 7-day window, inside a 90-day one.
	opsMustExec(t, server, "INSERT INTO item_modifications (item_id, user_id, action, detail, source, created_at) VALUES (?, ?, 'added', '', 'web', datetime('now', '-60 days'))", itemID, userID)

	get := func(days string) map[string]interface{} {
		t.Helper()
		rr := doRequest(server.handleAdminAnalytics, "GET", "/api/admin/analytics?days="+days, nil, []*http.Cookie{adminCookie})
		if rr.Code != http.StatusOK {
			t.Fatalf("analytics days=%s: got %d, want 200: %s", days, rr.Code, rr.Body.String())
		}
		return parseJSON(rr)
	}

	week := get("7")
	if got := opsJSONInt(week, "items_created"); got != 1 {
		t.Errorf("items_created (7 days) = %d, want 1 (the windowed query must run through the wrapper)", got)
	}
	if src, _ := week["items_by_source"].(map[string]interface{}); src["web"] != float64(1) {
		t.Errorf("items_by_source = %v, want web:1", week["items_by_source"])
	}
	if dept, _ := week["items_by_department"].(map[string]interface{}); dept["Dairy"] != float64(1) {
		t.Errorf("items_by_department = %v, want Dairy:1", week["items_by_department"])
	}
	if act, _ := week["events_by_action"].(map[string]interface{}); act["added"] != float64(1) || act["removed"] != float64(1) {
		t.Errorf("events_by_action = %v, want added:1 removed:1", week["events_by_action"])
	}
	days, _ := week["events_by_day"].([]interface{})
	if len(days) == 0 {
		t.Fatalf("events_by_day is empty, want today's two events: %v", week)
	}
	total := 0
	for _, d := range days {
		total += opsJSONInt(d.(map[string]interface{}), "count")
	}
	if total != 2 {
		t.Errorf("events_by_day sums to %d, want 2", total)
	}

	quarter := get("90")
	if got := opsJSONInt(quarter, "items_created"); got != 2 {
		t.Errorf("items_created (90 days) = %d, want 2", got)
	}
}

// Auth guard, passes before and after: a normal user gets 403 and no session
// gets 401 on both admin reporting endpoints, whatever the handle.
func TestAdminDashboard_NonAdminForbidden_PlainPgx(t *testing.T) {
	server := newPlainPgxServer(t)
	userCookie, _ := loginUser(t, server, "5550320004")

	endpoints := []struct {
		name    string
		path    string
		handler http.HandlerFunc
	}{
		{"dashboard", "/api/admin/dashboard?days=7", server.handleAdminDashboard},
		{"analytics", "/api/admin/analytics?days=7", server.handleAdminAnalytics},
	}
	for _, e := range endpoints {
		if rr := doRequest(e.handler, "GET", e.path, nil, []*http.Cookie{userCookie}); rr.Code != http.StatusForbidden {
			t.Errorf("%s as a normal user: got %d, want 403", e.name, rr.Code)
		}
		if rr := doRequest(e.handler, "GET", e.path, nil, nil); rr.Code != http.StatusUnauthorized {
			t.Errorf("%s with no session: got %d, want 401", e.name, rr.Code)
		}
	}
}

// adminDB must hand the handlers the PGDB wrapper itself. The comparison goes
// through an interface so the test builds both before and after the fix: before
// it, adminDB returned *sql.DB (a direct `==` does not compile against *PGDB).
func TestAdminDB_ReturnsWrapper(t *testing.T) {
	server := newTestServer(t)
	var got interface{} = server.adminDB()
	var want interface{} = server.db
	if got != want {
		t.Errorf("adminDB() returned %T, want the server's %T wrapper (pointer equality)", got, want)
	}
}
