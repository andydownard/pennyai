package main

// SIM-1: the weekly cohort label pairs the ISO week with the ISO year.
//
// processUserCohorts built the label from strftime('%Y') and strftime('%W'),
// which pgcompat turns into EXTRACT(YEAR) (the calendar year) and EXTRACT(WEEK)
// (the ISO week). Around New Year the two disagree: a user created on
// 2025-12-29 is in ISO week 2026-W01 but was stored as 2025-W01, the label of
// 2025-01-02.

import (
	"net/http"
	"regexp"
	"testing"
)

func sim1Exec(t *testing.T, server *Server, query string, args ...interface{}) {
	t.Helper()
	if _, err := server.db.Exec(query, args...); err != nil {
		t.Fatalf("fixture %q: %v", query, err)
	}
}

// sim1User inserts a user created at createdAt (a timestamp string with an
// explicit UTC offset).
func sim1User(t *testing.T, server *Server, id, phone, createdAt string) {
	t.Helper()
	sim1Exec(t, server, "INSERT INTO users (id, phone, created_at) VALUES (?, ?, ?)", id, phone, createdAt)
}

func sim1Label(t *testing.T, server *Server, userID string) string {
	t.Helper()
	var label string
	if err := server.db.QueryRow("SELECT cohort_week FROM user_cohorts WHERE user_id = ?", userID).Scan(&label); err != nil {
		t.Fatalf("no user_cohorts row for %s: %v", userID, err)
	}
	return label
}

func TestProcessUserCohorts_ISOWeekAtYearBoundary(t *testing.T) {
	server := newTestServer(t)
	sim1User(t, server, "u-a", "5550322001", "2025-12-29 12:00:00+00")
	sim1User(t, server, "u-b", "5550322002", "2025-01-02 12:00:00+00")

	server.processUserCohorts()

	if got := sim1Label(t, server, "u-a"); got != "2026-W01" {
		t.Errorf("created 2025-12-29 (Monday of ISO 2026-W01): cohort_week = %q, want 2026-W01", got)
	}
	if got := sim1Label(t, server, "u-b"); got != "2025-W01" {
		t.Errorf("created 2025-01-02: cohort_week = %q, want 2025-W01", got)
	}
}

func TestProcessUserCohorts_Week53BelongsToPreviousISOYear(t *testing.T) {
	server := newTestServer(t)
	sim1User(t, server, "u-fri", "5550322003", "2027-01-01 12:00:00+00")

	server.processUserCohorts()

	if got := sim1Label(t, server, "u-fri"); got != "2026-W53" {
		t.Errorf("created 2027-01-01 (ISO week 53 of 2026): cohort_week = %q, want 2026-W53", got)
	}
}

// The label is ISO year and ISO week for every day around the turn of a year,
// whichever side of the calendar boundary the day falls on.
func TestProcessUserCohorts_ISOWeekAroundNewYear(t *testing.T) {
	server := newTestServer(t)
	cases := []struct {
		id, createdAt, want string
	}{
		{"d-2024-12-29", "2024-12-29 12:00:00+00", "2024-W52"}, // Sunday before ISO 2025-W01
		{"d-2024-12-30", "2024-12-30 12:00:00+00", "2025-W01"}, // Monday: ISO 2025-W01 begins
		{"d-2025-12-28", "2025-12-28 12:00:00+00", "2025-W52"}, // Sunday before ISO 2026-W01
		{"d-2025-12-29", "2025-12-29 12:00:00+00", "2026-W01"},
		{"d-2026-01-01", "2026-01-01 12:00:00+00", "2026-W01"}, // Thursday, calendar 2026 and ISO 2026
		{"d-2026-12-28", "2026-12-28 12:00:00+00", "2026-W53"}, // 2026 has 53 ISO weeks
		{"d-2026-12-31", "2026-12-31 12:00:00+00", "2026-W53"},
		{"d-2027-01-03", "2027-01-03 12:00:00+00", "2026-W53"}, // Sunday, still ISO 2026
		{"d-2027-01-04", "2027-01-04 12:00:00+00", "2027-W01"},
		{"d-2021-01-03", "2021-01-03 12:00:00+00", "2020-W53"}, // 2020 had 53 ISO weeks
	}
	for i, c := range cases {
		sim1User(t, server, c.id, "555032210"+string(rune('0'+i)), c.createdAt)
	}

	server.processUserCohorts()

	for _, c := range cases {
		if got := sim1Label(t, server, c.id); got != c.want {
			t.Errorf("created %s: cohort_week = %q, want %q", c.createdAt, got, c.want)
		}
	}
}

// Idempotency: the daily job upserts every user, so running it twice leaves one
// row per user with the same label.
func TestProcessUserCohorts_RerunDoesNotDuplicate(t *testing.T) {
	server := newTestServer(t)
	sim1User(t, server, "u-a", "5550322201", "2025-12-29 12:00:00+00")
	sim1User(t, server, "u-b", "5550322202", "2025-01-02 12:00:00+00")
	sim1User(t, server, "u-c", "5550322203", "2026-03-01 12:00:00+00")
	ids := []string{"u-a", "u-b", "u-c"}

	server.processUserCohorts()
	first := map[string]string{}
	for _, id := range ids {
		first[id] = sim1Label(t, server, id)
	}
	server.processUserCohorts()

	for _, id := range ids {
		var n int
		if err := server.db.QueryRow("SELECT COUNT(*) FROM user_cohorts WHERE user_id = ?", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("user_cohorts rows for %s after two runs = %d, want 1", id, n)
		}
		if got := sim1Label(t, server, id); got != first[id] {
			t.Errorf("label for %s changed between runs: %q -> %q", id, first[id], got)
		}
	}
}

// The label keeps its shape: four digits, "-W", two digits.
func TestProcessUserCohorts_LabelShapeUnchanged(t *testing.T) {
	server := newTestServer(t)
	sim1User(t, server, "u-mid", "5550322301", "2026-03-01 12:00:00+00")
	sim1User(t, server, "u-early", "5550322302", "2026-01-05 12:00:00+00") // ISO week 2: a single digit must be padded

	server.processUserCohorts()

	shape := regexp.MustCompile(`^\d{4}-W\d{2}$`)
	for id, want := range map[string]string{"u-mid": "2026-W09", "u-early": "2026-W02"} {
		got := sim1Label(t, server, id)
		if !shape.MatchString(got) {
			t.Errorf("%s: cohort_week %q does not match ^\\d{4}-W\\d{2}$", id, got)
		}
		if got != want {
			t.Errorf("%s: cohort_week = %q, want %q", id, got, want)
		}
	}
}

// Rows already stored with the old calendar-year label heal on the next run,
// because the job upserts every user: no migration is needed.
func TestProcessUserCohorts_HealsStoredLabel(t *testing.T) {
	server := newTestServer(t)
	sim1User(t, server, "u-a", "5550322401", "2025-12-29 12:00:00+00")
	sim1Exec(t, server, "INSERT INTO user_cohorts (user_id, cohort_week) VALUES ('u-a', '2025-W01')")

	server.processUserCohorts()

	if got := sim1Label(t, server, "u-a"); got != "2026-W01" {
		t.Errorf("stored label after the next run = %q, want it healed to 2026-W01", got)
	}
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM user_cohorts WHERE user_id = 'u-a'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("user_cohorts rows for u-a = %d, want 1 (updated, not added)", n)
	}
}

// The admin cohort endpoint keeps cohort_week a string and now groups the
// users who signed up in the same ISO week: 2025-12-29 and 2026-01-02 are both
// in 2026-W01, and neither shares a cohort with 2025-01-02.
func TestProcessUserCohorts_CohortAnalysisGroupsByISOWeek(t *testing.T) {
	server := newTestServer(t)
	adminCookie := loginAdmin(t, server)
	sim1User(t, server, "u-mon", "5550322501", "2025-12-29 12:00:00+00")
	sim1User(t, server, "u-fri", "5550322502", "2026-01-02 12:00:00+00")
	sim1User(t, server, "u-old", "5550322503", "2025-01-02 12:00:00+00")

	server.processUserCohorts()

	rr := doRequest(server.handleCohortAnalysis, "GET", "/api/admin/cohort-analysis", nil, []*http.Cookie{adminCookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("cohort-analysis: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	cohorts, _ := parseJSON(rr)["cohorts"].([]interface{})
	counts := map[string]int{}
	for _, c := range cohorts {
		row := c.(map[string]interface{})
		week, ok := row["cohort_week"].(string)
		if !ok {
			t.Fatalf("cohort_week is %T (%v), want a string", row["cohort_week"], row["cohort_week"])
		}
		users, _ := row["user_count"].(float64)
		counts[week] = int(users)
	}
	if counts["2026-W01"] != 2 {
		t.Errorf("2026-W01 holds %d users, want 2 (2025-12-29 and 2026-01-02): %v", counts["2026-W01"], counts)
	}
	if counts["2025-W01"] != 1 {
		t.Errorf("2025-W01 holds %d users, want 1 (2025-01-02 only): %v", counts["2025-W01"], counts)
	}
}

// The year-boundary labels on a production-shaped handle (plain pgx driver
// wrapped in PGDB, see newPlainPgxServer): the TO_CHAR expression must reach
// PostgreSQL converted by the wrapper alone.
func TestProcessUserCohorts_ISOWeekAtYearBoundary_PlainPgx(t *testing.T) {
	server := newPlainPgxServer(t)
	sim1User(t, server, "u-a", "5550322601", "2025-12-29 12:00:00+00")
	sim1User(t, server, "u-b", "5550322602", "2027-01-01 12:00:00+00")

	server.processUserCohorts()

	if got := sim1Label(t, server, "u-a"); got != "2026-W01" {
		t.Errorf("created 2025-12-29: cohort_week = %q, want 2026-W01", got)
	}
	if got := sim1Label(t, server, "u-b"); got != "2026-W53" {
		t.Errorf("created 2027-01-01: cohort_week = %q, want 2026-W53", got)
	}
}
