package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

// A/B Testing Infrastructure
//
// How it works:
// 1. Create a test:    POST /api/admin/ab-tests  { name, variants, metric, min_sample, measurement_days }
// 2. Assign variant:   GET  /api/ab/variant?test=swap_card_layout  (by household, see abAssignment)
// 3. Track event:      POST /api/ab/event  { test, event, value }  (value defaults to 1; 0 stays 0)
// 4. Check results:    GET  /api/admin/ab-tests/:name/results
// 5. Resolve:          POST /api/admin/ab-tests/:name/resolve  { winner }
//
// Automated analysis runs via cron (see scheduled task) and resolves tests
// when sample size is sufficient and statistical significance is reached.

// initABTables creates the A/B testing tables. Call from initDB().
func initABTables(db dbExecer) error {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS ab_tests (
			id SERIAL PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			description TEXT,
			variants JSONB NOT NULL DEFAULT '["control","variant"]'::jsonb,
			key_metric TEXT NOT NULL,
			min_sample_per_variant INTEGER NOT NULL DEFAULT 100,
			measurement_days INTEGER NOT NULL DEFAULT 7,
			traffic_pct INTEGER NOT NULL DEFAULT 50,
			status TEXT NOT NULL DEFAULT 'active',
			winner TEXT,
			created_at TIMESTAMPTZ DEFAULT NOW(),
			resolved_at TIMESTAMPTZ
		);

		CREATE TABLE IF NOT EXISTS ab_events (
			id SERIAL PRIMARY KEY,
			test_name TEXT NOT NULL,
			user_id TEXT NOT NULL,
			variant TEXT NOT NULL,
			event TEXT NOT NULL,
			value DOUBLE PRECISION DEFAULT 1.0,
			created_at TIMESTAMPTZ DEFAULT NOW()
		);

		CREATE INDEX IF NOT EXISTS idx_ab_events_test ON ab_events(test_name, event);
		CREATE INDEX IF NOT EXISTS idx_ab_events_user ON ab_events(test_name, user_id);
	`)
	if err != nil {
		return err
	}

	// HYG-17: one row per user per event per test. Rows written before this
	// index may repeat; the later copies get ':dup:<id>' on the event so they
	// no longer collide or count as the key metric. No row is deleted.
	if _, err := db.Exec(`UPDATE ab_events e SET event = e.event || ':dup:' || e.id
		WHERE EXISTS (SELECT 1 FROM ab_events e2
			WHERE e2.test_name = e.test_name AND e2.user_id = e.user_id AND e2.event = e.event AND e2.id < e.id)`); err != nil {
		log.Printf("[schema] WARNING HYG-17 ab_events dedupe failed: %v", err)
	}
	createIndexIfNotExists(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_ab_events_one_per_user
		ON ab_events(test_name, user_id, event)`)

	// Seed the onboarding A/B test if it doesn't exist
	db.Exec(`INSERT INTO ab_tests (name, description, variants, key_metric, min_sample_per_variant, measurement_days, traffic_pct)
		VALUES ('onboarding_v2', 'New onboarding: brand defaults + item-based household invite',
		'["control","brand_defaults"]'::jsonb, 'items_added_day1', 50, 14, 50)
		ON CONFLICT DO NOTHING`)

	// Seed the swap CTA copy A/B test -- testing acceptance rate impact of CTA wording
	db.Exec(`INSERT INTO ab_tests (name, description, variants, key_metric, min_sample_per_variant, measurement_days, traffic_pct)
		VALUES ('swap_cta_copy', 'Swap card CTA: try_it (control) vs save_amount vs swap',
		'["try_it","save_amount","swap"]'::jsonb, 'swap_accepted', 100, 14, 100)
		ON CONFLICT DO NOTHING`)

	return nil
}

// abHouseholdSplit names the one-time data migration run when assignment moved
// to households (FIX_LIST row 54; decided for Andy 2026-12-13), for the two
// tests live then:
//   - onboarding_v2 restarts: its measurement window starts again, and its
//     events from the old per-person split are kept but renamed (":old_split"),
//     so they no longer count as the key metric.
//   - swap_cta_copy is paused: since PR 159 the swap card shows everyone the
//     same words, so it measures nothing. A paused test serves no variant and
//     records no events; its old events stay as they were.
const abHouseholdSplit = "ab_tests_household_split_2026_12_13"

func startABHouseholdSplit(db *sql.DB) error {
	return runDataMigrationOnce(db, abHouseholdSplit, `
		WITH paused AS (
			UPDATE ab_tests SET status = 'paused'
			WHERE status = 'active' AND name = 'swap_cta_copy'
			RETURNING name
		), restarted AS (
			UPDATE ab_tests SET created_at = NOW()
			WHERE status = 'active' AND name = 'onboarding_v2'
			RETURNING name
		)
		UPDATE ab_events SET event = event || ':old_split'
		WHERE test_name IN (SELECT name FROM restarted)`)
}

// ABTest represents an active A/B test
type ABTest struct {
	ID                  int       `json:"id"`
	Name                string    `json:"name"`
	Description         string    `json:"description"`
	Variants            []string  `json:"variants"`
	KeyMetric           string    `json:"key_metric"`
	MinSamplePerVariant int       `json:"min_sample_per_variant"`
	MeasurementDays     int       `json:"measurement_days"`
	TrafficPct          int       `json:"traffic_pct"`
	Status              string    `json:"status"`
	Winner              *string   `json:"winner"`
	CreatedAt           time.Time `json:"created_at"`
	ResolvedAt          *time.Time `json:"resolved_at"`
}

// getVariant determines which variant a user sees for a given test.
// Assignment is by household (abAssignment), so everyone on one list sees the
// same variant. A resolved test serves its winner to everyone. Returns empty
// string if the test does not exist, is not active (and not resolved with a
// winner), or the user is not in the test.
func getVariant(db dbExecer, testName string, userID string) (string, error) {
	variant, _, err := abAssignment(db, testName, userID)
	return variant, err
}

// abUnit is what a test assigns: the household, so two people sharing a list
// never see two versions of one feature (FIX_LIST row 54). A person with no
// household is their own unit.
func abUnit(userID string, householdID int64) string {
	if householdID > 0 {
		return "h:" + strconv.FormatInt(householdID, 10)
	}
	return "u:" + userID
}

// abHash places a unit in a test. The test name salts it, so each test splits
// households on its own; the same unit always lands in the same place.
func abHash(testName, unit string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(testName))
	h.Write([]byte{0})
	h.Write([]byte(unit))
	return h.Sum32()
}

// abAssignment is getVariant plus the test's status, read in the same query, for
// callers that must tell an active test from a resolved one. The status is empty
// when the test does not exist. The user's household is read in that query too.
func abAssignment(db dbExecer, testName string, userID string) (variant, status string, err error) {
	var variantsJSON, winner string
	var trafficPct int
	var householdID int64
	err = db.QueryRow(
		`SELECT variants, traffic_pct, status, COALESCE(winner,''),
		        COALESCE((SELECT household_id FROM users WHERE id = ?), 0)
		 FROM ab_tests WHERE name = ?`,
		userID, testName,
	).Scan(&variantsJSON, &trafficPct, &status, &winner, &householdID)
	if err == sql.ErrNoRows {
		return "", "", nil // Test doesn't exist — default behavior
	}
	if err != nil {
		return "", "", err
	}
	if status == "resolved" && winner != "" {
		return winner, status, nil // Resolved: everyone gets the winner
	}
	if status != "active" {
		return "", status, nil // Test not active
	}

	var variants []string
	if err := json.Unmarshal([]byte(variantsJSON), &variants); err != nil {
		return "", status, fmt.Errorf("invalid variants JSON: %w", err)
	}
	if len(variants) < 2 {
		return "", status, fmt.Errorf("test %s has fewer than 2 variants", testName)
	}

	h := abHash(testName, abUnit(userID, householdID))
	if int(h%100) >= trafficPct {
		return variants[0], status, nil // Control (outside traffic %)
	}

	// Deterministic variant assignment within traffic %
	return variants[int(h/100%uint32(len(variants)))], status, nil
}

// abEventMaxValue bounds an event's value, so one row cannot decide a test.
const abEventMaxValue = 1000

// clampABValue keeps a value in [0, abEventMaxValue]; NaN and infinities count as 1.
func clampABValue(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 1
	}
	return math.Min(math.Max(v, 0), abEventMaxValue)
}

// trackABEvent records a metric event for an A/B test. Only an active test
// collects events: getVariant answers for a resolved test too (its winner), but
// a resolved test is finished. Only the test's key metric is recorded, the value
// is clamped, and a user has at most one row per event: a repeat, even a raced
// one, keeps the first row (idx_ab_events_one_per_user).
func trackABEvent(db dbExecer, testName string, userID string, event string, value float64) error {
	variant, status, err := abAssignment(db, testName, userID)
	if err != nil || status != "active" || variant == "" {
		return err // Silently skip if test not active
	}

	// The key-metric and active checks sit in the INSERT itself, so a test
	// resolved meanwhile records nothing.
	_, err = db.Exec(
		`INSERT INTO ab_events (test_name, user_id, variant, event, value)
		 SELECT t.name, ?, ?, t.key_metric, CAST(? AS DOUBLE PRECISION) FROM ab_tests t
		 WHERE t.name = ? AND t.status = 'active' AND t.key_metric = ?
		   AND NOT EXISTS (SELECT 1 FROM ab_events e WHERE e.test_name = t.name AND e.user_id = ? AND e.event = t.key_metric)
		 ON CONFLICT DO NOTHING`,
		userID, variant, clampABValue(value), testName, event, userID,
	)
	return err
}

// ABResult holds the analysis results for one variant
type ABResult struct {
	Variant    string  `json:"variant"`
	Count      int     `json:"count"`
	Sum        float64 `json:"sum"`
	Mean       float64 `json:"mean"`
	UniqueUsers int    `json:"unique_users"`
}

// ABAnalysis holds the full analysis for a test
type ABAnalysis struct {
	TestName       string     `json:"test_name"`
	Status         string     `json:"status"`
	Results        []ABResult `json:"results"`
	SufficientData bool       `json:"sufficient_data"`
	Significant    bool       `json:"significant"`
	Recommendation string     `json:"recommendation"`
	DaysSinceStart int        `json:"days_since_start"`
}

// analyzeABTest runs statistical analysis on a test
func analyzeABTest(db dbExecer, testName string) (*ABAnalysis, error) {
	var test ABTest
	var variantsJSON string
	var winner sql.NullString
	var resolvedAt sql.NullTime
	err := db.QueryRow(
		`SELECT id, name, COALESCE(description,''), variants, key_metric,
		 min_sample_per_variant, measurement_days, traffic_pct, status,
		 winner, created_at, resolved_at
		 FROM ab_tests WHERE name = ?`,
		testName,
	).Scan(&test.ID, &test.Name, &test.Description, &variantsJSON,
		&test.KeyMetric, &test.MinSamplePerVariant, &test.MeasurementDays,
		&test.TrafficPct, &test.Status, &winner, &test.CreatedAt, &resolvedAt)
	if err != nil {
		return nil, err
	}

	var variants []string
	json.Unmarshal([]byte(variantsJSON), &variants)

	daysSinceStart := int(time.Since(test.CreatedAt).Hours() / 24)

	analysis := &ABAnalysis{
		TestName:       testName,
		Status:         test.Status,
		DaysSinceStart: daysSinceStart,
	}

	// Get results per variant for the key metric
	allSufficient := true
	for _, v := range variants {
		var count int
		var sum float64
		var uniqueUsers int
		db.QueryRow(
			`SELECT COUNT(*), COALESCE(SUM(value), 0), COUNT(DISTINCT user_id)
			 FROM ab_events WHERE test_name = ? AND variant = ? AND event = ?`,
			testName, v, test.KeyMetric,
		).Scan(&count, &sum, &uniqueUsers)

		mean := 0.0
		if count > 0 {
			mean = sum / float64(count)
		}

		analysis.Results = append(analysis.Results, ABResult{
			Variant:     v,
			Count:       count,
			Sum:         sum,
			Mean:        mean,
			UniqueUsers: uniqueUsers,
		})

		if uniqueUsers < test.MinSamplePerVariant {
			allSufficient = false
		}
	}

	analysis.SufficientData = allSufficient && daysSinceStart >= test.MeasurementDays

	// Simple significance check: if best variant is >10% better than control
	// and we have sufficient data, recommend it
	if analysis.SufficientData && len(analysis.Results) >= 2 {
		control := analysis.Results[0]
		bestIdx := 0
		bestMean := control.Mean
		for i, r := range analysis.Results {
			if r.Mean > bestMean {
				bestMean = r.Mean
				bestIdx = i
			}
		}

		if control.Mean > 0 {
			lift := (bestMean - control.Mean) / control.Mean
			if math.Abs(lift) > 0.10 { // >10% lift
				analysis.Significant = true
				if bestIdx == 0 {
					analysis.Recommendation = fmt.Sprintf("Control wins (%.1f%% better). Revert variant.", lift*100)
				} else {
					analysis.Recommendation = fmt.Sprintf("%s wins with %.1f%% lift. Ship to 100%%.", analysis.Results[bestIdx].Variant, lift*100)
				}
			} else {
				analysis.Recommendation = "No significant difference. Consider extending test or testing a bolder variant."
			}
		} else {
			if bestMean > 0 {
				analysis.Significant = true
				analysis.Recommendation = fmt.Sprintf("%s wins (control has zero events). Ship to 100%%.", analysis.Results[bestIdx].Variant)
			} else {
				analysis.Recommendation = "No events recorded for key metric. Check instrumentation."
			}
		}
	} else if !allSufficient {
		analysis.Recommendation = "Insufficient data. Continue collecting."
	} else {
		analysis.Recommendation = fmt.Sprintf("Measurement period not reached (%d/%d days). Continue.", daysSinceStart, test.MeasurementDays)
	}

	return analysis, nil
}

// --- HTTP Handlers ---

// handleGetVariant returns the variant for the current user
// GET /api/ab/variant?test=test_name
func handleGetVariant(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.requireSession(w, r)
		if !ok {
			return
		}

		testName := r.URL.Query().Get("test")
		if testName == "" {
			writeBadRequest(w, "test parameter required")
			return
		}

		variant, err := getVariant(s.db, testName, session.UserID)
		if err != nil {
			log.Printf("ab: getVariant error: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}

		writeJSON(w, http.StatusOK, map[string]string{"variant": variant})
	}
}

// abEventLimiter caps event POSTs per user. Keyed by server and user so separate
// Server instances never share a bucket.
var abEventLimiter sync.Map

type abEventKey struct {
	srv    *Server
	userID string
}

const (
	abEventWindow  = time.Minute
	abEventMax     = 60
	abEventMaxName = 64
)

// handleTrackABEvent records a metric event
// POST /api/ab/event  { "test": "name", "event": "metric_name", "value": 1.0 }
//
// Fire and forget: an event that is not recorded (unknown test, not the test's
// key metric, a repeat) still answers 200. Over-long names answer 400; more than
// abEventMax calls a minute from one user answer 429.
func handleTrackABEvent(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.requireSession(w, r)
		if !ok {
			return
		}

		var req struct {
			Test  string   `json:"test"`
			Event string   `json:"event"`
			Value *float64 `json:"value"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON")
			return
		}
		if req.Test == "" || req.Event == "" {
			writeBadRequest(w, "test and event required")
			return
		}
		if len(req.Test) > abEventMaxName || len(req.Event) > abEventMaxName {
			writeBadRequest(w, "test or event name too long")
			return
		}
		if checkRateLimitBucket(&abEventLimiter, abEventKey{s, session.UserID}, abEventWindow, abEventMax) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many requests. Try again later."})
			return
		}
		// A missing value counts as 1; a value sent is stored as sent, so 0 stays 0.
		value := 1.0
		if req.Value != nil {
			value = *req.Value
		}

		if err := trackABEvent(s.db, req.Test, session.UserID, req.Event, value); err != nil {
			log.Printf("ab: trackEvent error: %v", err)
		}

		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

// handleCreateABTest creates a new A/B test (admin only)
// POST /api/admin/ab-tests
func handleCreateABTest(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.requireAdmin(w, r); !ok {
			return
		}
		var req struct {
			Name            string   `json:"name"`
			Description     string   `json:"description"`
			Variants        []string `json:"variants"`
			KeyMetric       string   `json:"key_metric"`
			MinSample       int      `json:"min_sample"`
			MeasurementDays int      `json:"measurement_days"`
			TrafficPct      int      `json:"traffic_pct"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeBadRequest(w, "invalid JSON")
			return
		}
		if req.Name == "" || req.KeyMetric == "" {
			writeBadRequest(w, "name and key_metric required")
			return
		}
		if len(req.Variants) < 2 {
			req.Variants = []string{"control", "variant"}
		}
		if req.MinSample == 0 {
			req.MinSample = 100
		}
		if req.MeasurementDays == 0 {
			req.MeasurementDays = 7
		}
		if req.TrafficPct == 0 {
			req.TrafficPct = 50
		}

		variantsJSON, _ := json.Marshal(req.Variants)
		_, err := s.db.Exec(
			`INSERT INTO ab_tests (name, description, variants, key_metric, min_sample_per_variant, measurement_days, traffic_pct)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			req.Name, req.Description, string(variantsJSON), req.KeyMetric, req.MinSample, req.MeasurementDays, req.TrafficPct,
		)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create test"})
			return
		}

		writeJSON(w, http.StatusCreated, map[string]string{"status": "created", "name": req.Name})
	}
}

// handleABTestResults returns analysis for a test (admin only)
// GET /api/admin/ab-tests/:name/results
func handleABTestResults(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.requireAdmin(w, r); !ok {
			return
		}
		testName := r.PathValue("name")
		if testName == "" {
			writeBadRequest(w, "test name required")
			return
		}

		analysis, err := analyzeABTest(s.db, testName)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "analysis failed"})
			return
		}

		writeJSON(w, http.StatusOK, analysis)
	}
}

// abResolveLimiter caps resolve POSTs per admin. Keyed by server and admin user
// so separate Server instances never share a bucket.
var abResolveLimiter sync.Map

type abResolveKey struct {
	srv     *Server
	adminID string
}

const (
	abResolveWindow = 10 * time.Minute
	abResolveMax    = 60
)

// handleResolveABTest marks a test as resolved with a winner (admin only)
// POST /api/admin/ab-tests/:name/resolve  { "winner": "variant" }
//
// The winner must be one of the test's variants (404 for an unknown test, 400
// for any other winner). A test resolves once: the UPDATE only matches an active
// test, so a second resolve never rewrites the winner. Repeating the same winner
// is a retry and answers 200 with the same body; a different winner answers 409
// with the winner on record. An admin gets abResolveMax calls per window, then 429.
func handleResolveABTest(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		admin, ok := s.requireAdmin(w, r)
		if !ok {
			return
		}
		if checkRateLimitBucket(&abResolveLimiter, abResolveKey{s, admin.UserID}, abResolveWindow, abResolveMax) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many resolve requests. Try again later."})
			return
		}
		testName := r.PathValue("name")
		var req struct {
			Winner string `json:"winner"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Winner == "" {
			writeBadRequest(w, "winner required")
			return
		}

		var variantsJSON string
		err := s.db.QueryRow(`SELECT variants FROM ab_tests WHERE name = ?`, testName).Scan(&variantsJSON)
		if err == sql.ErrNoRows {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "test not found"})
			return
		}
		if err != nil {
			log.Printf("ab: resolve %q: loading test: %v", testName, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resolve failed"})
			return
		}
		var variants []string
		if err := json.Unmarshal([]byte(variantsJSON), &variants); err != nil {
			log.Printf("ab: resolve %q: invalid variants JSON: %v", testName, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resolve failed"})
			return
		}
		if !slices.Contains(variants, req.Winner) {
			writeBadRequest(w, "winner must be one of the test's variants")
			return
		}

		res, err := s.db.Exec(
			`UPDATE ab_tests SET status = 'resolved', winner = ?, resolved_at = CURRENT_TIMESTAMP WHERE name = ? AND status = 'active'`,
			req.Winner, testName,
		)
		if err != nil {
			log.Printf("ab: resolve %q: %v", testName, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resolve failed"})
			return
		}
		resolved, err := res.RowsAffected()
		if err != nil {
			log.Printf("ab: resolve %q: rows affected: %v", testName, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resolve failed"})
			return
		}
		if resolved == 0 {
			// The test was not active: it is already resolved. The same winner is a
			// retry; any other is refused and the winner on record is reported.
			var stored string
			if err := s.db.QueryRow(`SELECT COALESCE(winner,'') FROM ab_tests WHERE name = ?`, testName).Scan(&stored); err != nil {
				log.Printf("ab: resolve %q: reading winner: %v", testName, err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resolve failed"})
				return
			}
			if stored != req.Winner {
				writeJSON(w, http.StatusConflict, map[string]string{"error": "already resolved", "winner": stored})
				return
			}
		}

		writeJSON(w, http.StatusOK, map[string]string{"status": "resolved", "winner": req.Winner})
	}
}

// handleListABTests lists all A/B tests (admin only)
// GET /api/admin/ab-tests
func handleListABTests(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.requireAdmin(w, r); !ok {
			return
		}
		status := r.URL.Query().Get("status")
		query := `SELECT id, name, COALESCE(description,''), variants, key_metric,
				  min_sample_per_variant, measurement_days, traffic_pct, status,
				  COALESCE(winner,''), created_at FROM ab_tests`
		args := []any{}
		if status != "" {
			query += " WHERE status = ?"
			args = append(args, status)
		}
		query += " ORDER BY created_at DESC"

		rows, err := s.db.Query(query, args...)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "query failed"})
			return
		}
		defer rows.Close()

		var tests []map[string]any
		for rows.Next() {
			var id int
			var name, desc, variantsJSON, metric, st, winner string
			var minSample, days, pct int
			var createdAt time.Time
			rows.Scan(&id, &name, &desc, &variantsJSON, &metric, &minSample, &days, &pct, &st, &winner, &createdAt)
			tests = append(tests, map[string]any{
				"id": id, "name": name, "description": desc, "variants": variantsJSON,
				"key_metric": metric, "min_sample": minSample, "measurement_days": days,
				"traffic_pct": pct, "status": st, "winner": winner, "created_at": createdAt,
			})
		}
		if tests == nil {
			tests = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, tests)
	}
}
