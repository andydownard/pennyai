package main

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Account data (build requirement 6): in Penny settings a shopper downloads a
// file of their data or deletes their account.
//
//	GET  /api/account/export           the file: none, preparing or ready
//	POST /api/account/export           ask for the file (one at a time)
//	GET  /api/account/export/download  the file, by its link (no session needed)
//	POST /api/account/delete           without confirm: the alert's copy (409);
//	                                   with {"confirm": true}: delete the account
//
// A background job (buildPendingExports) writes the file: one JSON document of
// the shopper's own profile, list items, saved lists, swaps, rebates, receipt
// details, learned facts and settings, never a housemate's or a brand's data.
// Its link carries a random 256-bit token and works for accountExportTTL. With
// SendGrid configured the link is also emailed, once.
//
// Deleting signs the account out everywhere at once: its sessions go, and its
// Rally identity, email and referral code are detached, so no Clerk token,
// inbound email or referral reaches it again (a new Rally sign-in makes a new
// account). It leaves its household, and its unpaid rebates end, with any
// brand hold for them released. After accountPurgeDelay, purgeDueAccounts
// deletes its data and empties its users row. The money records that brand
// settlement and payouts need stay, pointing at that row, which names no one.

const (
	accountExportTTL        = 24 * time.Hour
	accountPurgeDelay       = 30 * 24 * time.Hour
	accountCallsPerHour     = 10 // per user, for each of the two POSTs (a delete's ask and confirm both count)
	accountExportBuildEvery = 5 * time.Second
	accountPurgeEvery       = time.Hour
)

// earningsAttachmentsDir is where POST /api/earnings/{id}/upload saves files.
var earningsAttachmentsDir = filepath.Join("data", "earnings-attachments")

// accountExportTokenRe is the shape of a download link's token.
var accountExportTokenRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// initAccountDataSchema creates the export and deletion tables. Additive only.
func initAccountDataSchema(db dbExecer) error {
	// One file per shopper. A new request replaces only an expired one.
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS account_exports (
		user_id      TEXT PRIMARY KEY REFERENCES users(id),
		status       TEXT NOT NULL DEFAULT 'preparing',
		requested_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		ready_at     TIMESTAMPTZ,
		expires_at   TIMESTAMPTZ,
		token        TEXT UNIQUE,
		file_json    TEXT,
		emailed_at   TIMESTAMPTZ
	)`); err != nil {
		return fmt.Errorf("creating account_exports table: %w", err)
	}
	createIndexIfNotExists(db, `CREATE INDEX IF NOT EXISTS idx_account_exports_preparing
		ON account_exports(requested_at) WHERE status = 'preparing'`)
	// One deletion request per account: the primary key makes a repeat a no-op.
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS account_deletions (
		user_id      TEXT PRIMARY KEY REFERENCES users(id),
		requested_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		purge_after  TIMESTAMPTZ NOT NULL,
		purged_at    TIMESTAMPTZ
	)`); err != nil {
		return fmt.Errorf("creating account_deletions table: %w", err)
	}
	createIndexIfNotExists(db, `CREATE INDEX IF NOT EXISTS idx_account_deletions_due
		ON account_deletions(purge_after) WHERE purged_at IS NULL`)
	return nil
}

// accountActionLimiter caps account data calls per user and action. Keyed by
// server too, so separate Server instances never share a bucket.
var accountActionLimiter sync.Map

type accountActionKey struct {
	srv    *Server
	action string
	userID string
}

// accountRateLimited reports whether userID used up this hour's calls of action,
// and if so answers 429.
func (s *Server) accountRateLimited(w http.ResponseWriter, action, userID string) bool {
	if !checkRateLimitBucket(&accountActionLimiter, accountActionKey{s, action, userID}, time.Hour, accountCallsPerHour) {
		return false
	}
	writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many tries. Wait a while and try again."})
	return true
}

// =============================================================================
// DOWNLOAD MY DATA
// =============================================================================

// accountExport is the file as the app shows it.
type accountExport struct {
	Status      string `json:"status"`                 // none, preparing or ready
	WillEmail   bool   `json:"will_email,omitempty"`   // preparing: the link will also be emailed
	DownloadURL string `json:"download_url,omitempty"` // ready: works for accountExportTTL
}

func accountExportPath(token string) string {
	return "/api/account/export/download?token=" + token
}

// exportEmailed reports whether a file's link is emailed to email.
func (s *Server) exportEmailed(email string) bool {
	return s.config.SendGridAPIKey != "" && email != ""
}

// accountExportState reads userID's file. An expired one is "none".
func (s *Server) accountExportState(userID string) (accountExport, error) {
	var status, email string
	var token sql.NullString
	var live bool
	err := s.db.QueryRow(`SELECT e.status, e.token, COALESCE(e.expires_at > NOW(), FALSE), u.email
		FROM account_exports e JOIN users u ON u.id = e.user_id WHERE e.user_id = ?`, userID).
		Scan(&status, &token, &live, &email)
	if errors.Is(err, sql.ErrNoRows) {
		return accountExport{Status: "none"}, nil
	}
	if err != nil {
		return accountExport{}, err
	}
	if status == "preparing" {
		return accountExport{Status: "preparing", WillEmail: s.exportEmailed(email)}, nil
	}
	if live && token.Valid {
		return accountExport{Status: "ready", DownloadURL: accountExportPath(token.String)}, nil
	}
	return accountExport{Status: "none"}, nil
}

// handleAccountExport handles GET and POST /api/account/export.
func (s *Server) handleAccountExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodPost {
		if s.accountRateLimited(w, "export", session.UserID) {
			return
		}
		// A waiting or still-valid file is kept, so a repeat request returns
		// it. Only an expired one is replaced.
		if _, err := s.db.Exec(`INSERT INTO account_exports (user_id) VALUES (?)
			ON CONFLICT (user_id) DO UPDATE SET status = 'preparing', requested_at = NOW(), ready_at = NULL,
				expires_at = NULL, token = NULL, file_json = NULL, emailed_at = NULL
			WHERE account_exports.status = 'ready' AND account_exports.expires_at <= NOW()`, session.UserID); err != nil {
			dbError(w, err, "Failed to start your file")
			return
		}
	}
	state, err := s.accountExportState(session.UserID)
	if err != nil {
		dbError(w, err, "Failed to load your file")
		return
	}
	writeJSON(w, http.StatusOK, state)
}

// handleAccountExportDownload handles GET /api/account/export/download?token=.
// The link is the key, so it works from the email without a session, and only
// while the file is ready and unexpired.
func (s *Server) handleAccountExportDownload(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	const gone = "This link has expired. Open Settings in Groflo to make a new file."
	token := r.URL.Query().Get("token")
	if !accountExportTokenRe.MatchString(token) {
		http.Error(w, gone, http.StatusNotFound)
		return
	}
	var file string
	err := s.db.QueryRow("SELECT file_json FROM account_exports WHERE token = ? AND status = 'ready' AND expires_at > NOW()", token).Scan(&file)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, gone, http.StatusNotFound)
		return
	}
	if err != nil {
		dbError(w, err, "Failed to load your file")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="groflo-data.json"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte(file))
}

// accountExportSQL builds the file for one user (its one "?") in one
// statement, so every section comes from the same snapshot. Each section reads
// only rows the user owns.
const accountExportSQL = `WITH me AS (SELECT * FROM users WHERE id = ?)
SELECT json_build_object(
	'exported_at', NOW(),
	'profile', (SELECT json_build_object('name', me.name, 'email', me.email, 'address', me.address,
		'joined', me.created_at, 'referral_code', me.referral_code) FROM me),
	'settings', (SELECT json_build_object(
		'learn_from_my_choices', me.penny_autotune = 1,
		'show_sponsored_deals', me.penny_deals = 1,
		'reorder_list_by_how_i_shop', me.store_order_enabled = 1,
		'convenience_or_savings', me.penny_slider,
		'allergies', COALESCE(d.allergens, '[]'::jsonb),
		'diets', COALESCE(d.diets, '[]'::jsonb),
		'brands_to_avoid', COALESCE(d.avoid_brands, '[]'::jsonb))
		FROM me LEFT JOIN user_dietary_profiles d ON d.user_id = me.id),
	'list_items', COALESCE((SELECT json_agg(json_build_object(
		'name', li.name, 'brand', li.brand, 'quantity', li.quantity, 'size', li.size,
		'department', li.department, 'notes', li.notes, 'checked', li.checked = 1,
		'urgent', li.urgent = 1, 'added_from', li.source, 'added_at', li.created_at) ORDER BY li.id)
		FROM list_items li JOIN me ON li.user_id = me.id), '[]'::json),
	'saved_lists', COALESCE((SELECT json_agg(json_build_object(
		'name', sl.name, 'store', sl.store_name, 'created_at', sl.created_at,
		'items', COALESCE((SELECT json_agg(json_build_object('name', si.name, 'brand', si.brand,
			'quantity', si.quantity, 'size', si.size, 'department', si.department, 'notes', si.notes) ORDER BY si.id)
			FROM saved_list_items si WHERE si.saved_list_id = sl.id), '[]'::json)) ORDER BY sl.id)
		FROM saved_lists sl JOIN me ON sl.user_id = me.id), '[]'::json),
	'swaps', COALESCE((SELECT json_agg(json_build_object(
		'action', se.action, 'brand', bd.offer_brand, 'product', bd.offer_product,
		'instead_of', bd.competitor_product, 'at', se.created_at) ORDER BY se.id)
		FROM swap_events se JOIN me ON se.user_id = me.id JOIN brand_deals bd ON bd.id = se.deal_id), '[]'::json),
	'rebates', COALESCE((SELECT json_agg(json_build_object(
		'amount_cents', sr.amount_cents, 'status', sr.status, 'brand', bd.offer_brand,
		'product', bd.offer_product, 'created_at', sr.created_at, 'verified_at', sr.verified_at,
		'issued_at', sr.issued_at) ORDER BY sr.id)
		FROM swap_rebates sr JOIN me ON sr.user_id = me.id JOIN brand_deals bd ON bd.id = sr.deal_id
		WHERE sr.status <> 'duplicate'), '[]'::json),
	'receipts', COALESCE((SELECT json_agg(json_build_object(
		'store', r.store_name, 'store_address', r.store_address, 'date', r.transaction_date,
		'subtotal_cents', r.subtotal_cents, 'tax_cents', r.tax_cents, 'total_cents', r.total_cents,
		'items_found', r.items_found, 'items_matched', r.items_matched, 'status', r.status,
		'uploaded_at', r.created_at) ORDER BY r.id)
		FROM receipts r JOIN me ON r.user_id = me.id), '[]'::json),
	'learned_facts', COALESCE((SELECT json_agg(json_build_object(
		'fact', pl.key, 'value', pl.value, 'confidence', pl.confidence, 'updated_at', pl.updated_at) ORDER BY pl.key)
		FROM penny_learnings pl JOIN me ON pl.scope = 'user' AND pl.scope_id = me.id), '[]'::json),
	'brand_preferences', COALESCE((SELECT json_agg(json_build_object(
		'category', bp.product_category, 'brand', bp.brand, 'times_picked', bp.pick_count,
		'last_picked', bp.last_picked) ORDER BY bp.product_category)
		FROM brand_preferences bp JOIN me ON bp.user_id = me.id), '[]'::json)
)`

// buildPendingExports writes every waiting file, one transaction each, and
// returns how many it wrote. Each file is taken with SKIP LOCKED, so any
// number of instances may run it at once.
func (s *Server) buildPendingExports() int {
	built := 0
	for built < 100 {
		ok, err := s.buildOneExport()
		if err != nil {
			log.Printf("[account] building a data file failed: %v", err)
			break
		}
		if !ok {
			break
		}
		built++
	}
	return built
}

func (s *Server) buildOneExport() (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var userID, email string
	err = tx.QueryRow(`SELECT e.user_id, u.email FROM account_exports e JOIN users u ON u.id = e.user_id
		WHERE e.status = 'preparing' ORDER BY e.requested_at LIMIT 1 FOR UPDATE OF e SKIP LOCKED`).Scan(&userID, &email)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var raw []byte
	if err := tx.QueryRow(accountExportSQL, userID).Scan(&raw); err != nil {
		return false, fmt.Errorf("data file for %s: %w", userID, err)
	}
	var file bytes.Buffer
	if err := json.Indent(&file, raw, "", "  "); err != nil {
		return false, err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return false, err
	}
	token := hex.EncodeToString(b)
	// The email is claimed in the write that makes the file ready, so it goes
	// out at most once, even if this process stops before sending it.
	send := s.exportEmailed(email)
	if _, err := tx.Exec(`UPDATE account_exports SET status = 'ready', file_json = ?, token = ?, ready_at = NOW(),
		expires_at = NOW() + make_interval(secs => ?), emailed_at = CASE WHEN ? THEN NOW() END WHERE user_id = ?`,
		file.String(), token, accountExportTTL.Seconds(), send, userID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if send {
		link := s.config.AppBaseURL + accountExportPath(token)
		lasts := "The link works for " + fullyFreeWindowText(accountExportTTL) + "."
		text := "Your Groflo data is ready. Download it here: " + link + "\n\n" + lasts
		page := `<p>Your Groflo data is ready.</p><p><a href="` + html.EscapeString(link) + `">Download your data</a></p><p>` + lasts + `</p>`
		// Never retried: a second try could send a second email, and the link
		// is in the app.
		if err := s.sendTransactionalEmailWithHeaders(email, "Your Groflo data is ready", text, page, nil); err != nil {
			log.Printf("[account] data file email for user %s failed: %v", userID, err)
		}
	}
	return true, nil
}

// clearExpiredExports deletes the files whose link has expired and returns
// how many.
func (s *Server) clearExpiredExports() int {
	res, err := s.db.Exec("DELETE FROM account_exports WHERE status = 'ready' AND expires_at <= NOW()")
	if err != nil {
		log.Printf("[account] clearing expired data files failed: %v", err)
		return 0
	}
	n, _ := res.RowsAffected()
	return int(n)
}

// startAccountDataJobs builds waiting files every few seconds and, from boot
// and then hourly, purges the deleted accounts that are due and clears expired
// files.
func (s *Server) startAccountDataJobs() {
	go tickLoop("accountExports", time.Tick(accountExportBuildEvery), func() { s.buildPendingExports() })
	hourly := func() {
		s.purgeDueAccounts()
		s.clearExpiredExports()
	}
	safeGo("accountPurge", func() {
		safely("accountPurge", hourly)
		tickLoop("accountPurge", time.Tick(accountPurgeEvery), hourly)
	})
}

// =============================================================================
// DELETE MY ACCOUNT
// =============================================================================

// accountDeleteNotice is the delete alert's copy for a shopper with
// availableCents to cash out and comingCents still coming.
func accountDeleteNotice(availableCents, comingCents int) string {
	const gone = "Your list and history are deleted within 30 days."
	switch {
	case availableCents > 0:
		return "You have " + signedDollars(availableCents) + " to cash out. Do that first. Money still coming can't be paid after you delete. " + gone
	case comingCents > 0:
		return "Money still coming can't be paid after you delete. " + gone
	}
	return gone
}

// unpaidRebateSQL selects swap_rebates (alias sr) still owed to the shopper:
// available now (payableRebateSQL) or still coming. 'issued' ones are on
// their way, 'paid' ones settled, and 'ended' and 'duplicate' ones worth
// nothing.
const unpaidRebateSQL = "sr.status IN ('pending', 'pending_purchase', 'verified')"

// handleAccountDelete handles POST /api/account/delete. Without
// {"confirm": true} it changes nothing and answers 409 with the alert's copy,
// from the shopper's money as it stands now. With it the account is deleted.
func (s *Server) handleAccountDelete(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if s.accountRateLimited(w, "delete", session.UserID) {
		return
	}
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if !req.Confirm {
		var available, coming int
		if err := s.db.QueryRow(`SELECT COALESCE(SUM(CASE WHEN `+payableRebateSQL+` THEN sr.amount_cents END), 0),
			COALESCE(SUM(CASE WHEN `+payableRebateSQL+` THEN NULL ELSE sr.amount_cents END), 0)
			FROM swap_rebates sr WHERE sr.user_id = ? AND `+unpaidRebateSQL,
			rebateHoldCutoff(), rebateHoldCutoff(), session.UserID).Scan(&available, &coming); err != nil {
			dbError(w, err, "Failed to load your account")
			return
		}
		writeJSON(w, http.StatusConflict, map[string]interface{}{"needs_confirm": true, "error": accountDeleteNotice(available, coming)})
		return
	}
	// Ending unpaid rebates releases brand holds, and money moves only while
	// its storage guards exist.
	if !s.moneyGuardsOK(w) {
		return
	}
	if err := s.deleteAccount(session.UserID); err != nil {
		dbError(w, err, "Failed to delete your account")
		return
	}
	// The sessions are gone from the database; drop the cached ones too.
	s.sessions.DeleteUserSessions(session.UserID)
	log.Printf("[account] user %s deleted their account", session.UserID)
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true})
}

// deleteAccount records userID's deletion request and, the first time, takes
// the account out of reach, in one transaction. A repeat (a double tap that
// raced the first) only deletes sessions again.
func (s *Server) deleteAccount(userID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The users row lock orders this after a concurrent delete, leave or join.
	var householdID int64
	if err := tx.QueryRow("SELECT COALESCE(household_id, 0) FROM users WHERE id = ? FOR UPDATE", userID).Scan(&householdID); err != nil {
		return err
	}
	res, err := tx.Exec("INSERT INTO account_deletions (user_id, purge_after) VALUES (?, NOW() + make_interval(secs => ?)) ON CONFLICT (user_id) DO NOTHING",
		userID, accountPurgeDelay.Seconds())
	if err != nil {
		return err
	}
	first, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if first == 1 {
		if err := detachFromHousehold(tx, userID); err != nil {
			return err
		}
		// A household nobody is left in keeps no name.
		if _, err := tx.Exec(`UPDATE households SET name = '' WHERE id = ?
			AND NOT EXISTS (SELECT 1 FROM household_members hm WHERE hm.household_id = households.id)`, householdID); err != nil {
			return err
		}
		if err := endUnpaidRebates(tx, userID); err != nil {
			return err
		}
		// No Rally sign-in, inbound email or referral code reaches the account
		// again, and "Learn from my choices" is off, so nothing learns about it.
		if _, err := tx.Exec("UPDATE users SET clerk_user_id = NULL, email = '', referral_code = NULL, penny_autotune = 0 WHERE id = ?", userID); err != nil {
			return err
		}
		for _, q := range []string{"DELETE FROM auth_methods WHERE user_id = ?", "DELETE FROM account_exports WHERE user_id = ?"} {
			if _, err := tx.Exec(q, userID); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec("DELETE FROM sessions WHERE user_id = ?", userID); err != nil {
		return err
	}
	return tx.Commit()
}

// endUnpaidRebates ends userID's unpaid rebates inside tx, so a deleted
// account is never paid, and gives any brand hold still open for them back to
// the brand. A fully_free reservation is freed by its own sweep, which
// releases the reservation of any rebate no longer pending_purchase.
func endUnpaidRebates(tx *PGTx, userID string) error {
	rows, err := tx.Query(`UPDATE swap_rebates sr SET status = 'ended', ended_reason = 'account_deleted'
		WHERE sr.user_id = ? AND `+unpaidRebateSQL+` RETURNING sr.swap_event_id`, userID)
	if err != nil {
		return err
	}
	var events []int
	for rows.Next() {
		var ev int
		if err := rows.Scan(&ev); err != nil {
			rows.Close()
			return err
		}
		events = append(events, ev)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, ev := range events {
		if _, err := ledgerReleaseHold(tx, ev, false); err != nil {
			return err
		}
	}
	return nil
}

// =============================================================================
// THE PURGE, accountPurgeDelay AFTER THE REQUEST
// =============================================================================

// accountTombstone empties every users column that could name the person. The
// row stays because the kept money records point at it.
var accountTombstone = []string{
	"phone = NULL", "email = ''", "display_name = ''", "name = ''", "address = ''",
	"referral_code = NULL", "clerk_user_id = NULL", "household_id = NULL", "profile_photo = ''",
	"last_cleared_items = '[]'::jsonb", "onboarding_flags = '{}'::jsonb", "referral_source = ''",
	"referred_by = ''", "nps_dismissed_at = ''", "sms_consent_at = NULL", "sms_consent_ip = ''",
	"sms_consent_user_agent = ''", "last_email_reply_at = NULL",
}

// accountPurgeSQL runs in order, in one transaction, when a deletion is due;
// each "?" takes the account's id. It deletes what the account made, said or
// taught Penny, then empties its users row. It keeps the money records brand
// settlement and payouts need: accepted swaps, their rebates and receipt
// claims, the receipts and lines those claims rest on, and redemptions.
var accountPurgeSQL = []string{
	// The list and what hangs off it.
	"DELETE FROM item_modifications WHERE user_id = ?",
	"DELETE FROM list_items WHERE user_id = ?",
	"UPDATE list_items SET claimed_by = NULL, claimed_at = NULL WHERE claimed_by = ?",
	"UPDATE list_items SET checked_by = NULL WHERE checked_by = ?",
	"DELETE FROM saved_lists WHERE user_id = ?",
	"DELETE FROM shared_links WHERE user_id = ?",
	"DELETE FROM shopping_trips WHERE user_id = ?",
	// Swaps that moved no money, and receipts and lines no claim rests on.
	"DELETE FROM swap_events se WHERE se.user_id = ? AND se.action <> 'accepted' AND NOT EXISTS (SELECT 1 FROM swap_rebates sr WHERE sr.swap_event_id = se.id)",
	"DELETE FROM swap_suppressions WHERE user_id = ?",
	"DELETE FROM swap_propagations WHERE source_user_id = ? OR adopter_user_id = ?",
	"DELETE FROM receipt_line_items li USING receipts r WHERE li.receipt_id = r.id AND r.user_id = ? AND NOT EXISTS (SELECT 1 FROM swap_claims c WHERE c.line_item_id = li.id)",
	"DELETE FROM receipts r WHERE r.user_id = ? AND NOT EXISTS (SELECT 1 FROM swap_claims c WHERE c.receipt_id = r.id)",
	"DELETE FROM receipt_uploads WHERE user_id = ?",
	"UPDATE swap_rebates SET attachment_path = '' WHERE user_id = ? AND attachment_path <> ''",
	// What Penny learned, and what the person told us.
	"DELETE FROM user_signals WHERE user_id = ?",
	"DELETE FROM penny_learnings WHERE scope = 'user' AND scope_id = ?",
	"DELETE FROM learning_forgotten WHERE user_id = ?",
	"DELETE FROM penny_context_cache WHERE user_id = ?",
	"DELETE FROM brand_choices WHERE user_id = ?",
	"DELETE FROM brand_preferences WHERE user_id = ?",
	"DELETE FROM user_dietary_profiles WHERE user_id = ?",
	"DELETE FROM department_order_events WHERE user_id = ?",
	"DELETE FROM user_swap_predictions WHERE user_id = ?",
	"DELETE FROM churn_signals WHERE user_id = ?",
	"DELETE FROM user_cohorts WHERE user_id = ?",
	"DELETE FROM savings_milestones WHERE user_id = ?",
	"DELETE FROM user_activity_days WHERE user_id = ?",
	"DELETE FROM ab_events WHERE user_id = ?",
	"DELETE FROM nps_responses WHERE user_id = ?",
	"DELETE FROM feedback_requests WHERE user_id = ?",
	"DELETE FROM bug_reports WHERE user_id = ?",
	"DELETE FROM profile_photos WHERE user_id = ?",
	"DELETE FROM inbound_emails WHERE user_id = ?",
	// Sign-in, household and referrals.
	"DELETE FROM sessions WHERE user_id = ?",
	"DELETE FROM auth_methods WHERE user_id = ?",
	"DELETE FROM password_resets WHERE user_id = ?",
	"DELETE FROM account_merges WHERE surviving_user = ? OR merged_user = ?",
	"DELETE FROM household_members WHERE user_id = ?",
	"DELETE FROM invites WHERE created_by = ?",
	"DELETE FROM referrals WHERE referrer_id = ? OR referred_id = ?",
	"DELETE FROM account_exports WHERE user_id = ?",
	"UPDATE users SET " + strings.Join(accountTombstone, ", ") + " WHERE id = ?",
}

// purgeDueAccounts purges every account whose deletion is due, one
// transaction each, and returns how many it purged.
func (s *Server) purgeDueAccounts() int {
	// Ending rebates releases brand holds: money moves only while its guards exist.
	if !s.moneyGuardsOK(nil) {
		return 0
	}
	purged := 0
	for purged < 100 {
		ok, err := s.purgeOneAccount()
		if err != nil {
			log.Printf("[account] purge failed: %v", err)
			break
		}
		if !ok {
			break
		}
		purged++
	}
	return purged
}

func (s *Server) purgeOneAccount() (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var userID string
	err = tx.QueryRow(`SELECT user_id FROM account_deletions WHERE purged_at IS NULL AND purge_after <= NOW()
		ORDER BY purge_after LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A payout that failed after the delete can put a rebate back to payable.
	if err := endUnpaidRebates(tx, userID); err != nil {
		return false, err
	}
	rows, err := tx.Query("SELECT attachment_path FROM swap_rebates WHERE user_id = ? AND attachment_path <> ''", userID)
	if err != nil {
		return false, err
	}
	var attachments []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return false, err
		}
		attachments = append(attachments, p)
	}
	rows.Close()
	for _, q := range accountPurgeSQL {
		args := make([]interface{}, strings.Count(q, "?"))
		for i := range args {
			args[i] = userID
		}
		if _, err := tx.Exec(q, args...); err != nil {
			return false, fmt.Errorf("purging %s (%s): %w", userID, q, err)
		}
	}
	if _, err := tx.Exec("UPDATE account_deletions SET purged_at = NOW() WHERE user_id = ?", userID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	for _, p := range attachments {
		removeEarningsAttachment(p)
	}
	log.Printf("[account] purged the data of deleted account %s", userID)
	return true, nil
}

// removeEarningsAttachment deletes an uploaded earnings attachment, and only a
// file inside earningsAttachmentsDir. Best effort: no row names it any more.
func removeEarningsAttachment(path string) {
	rel, err := filepath.Rel(earningsAttachmentsDir, filepath.Clean(path))
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		log.Printf("[account] removing an earnings attachment failed: %v", err)
	}
}
