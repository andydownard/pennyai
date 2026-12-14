package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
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
//	GET  /api/account/delete           the delete alert's copy and its confirm token
//	POST /api/account/delete           {"confirm": token}: delete the account
//
// A background job (buildPendingExports) writes the file: one JSON document of
// the shopper's own profile and settings, list and its history, saved lists,
// trips, swaps, rebates, payouts, receipts, learned facts and feedback, never a
// housemate's or a brand's data.
// Its link carries a random 256-bit token and works for accountExportTTL. With
// SendGrid configured the link is also emailed, once.
//
// Deleting signs the account out everywhere at once: its sessions go, and its
// Rally identity, email and referral code are detached, so no Clerk token,
// inbound email or referral reaches it again (a new Rally sign-in makes a new
// account). It leaves its household, its share links, trips and claims end,
// and its unpaid rebates end, with any brand hold for them released. Within
// accountPurgeDelay, purgeDueAccounts deletes its data and empties its users
// row. The money records that brand settlement and payouts need stay, pointing
// at that row, which names no one.

const (
	accountExportTTL        = 24 * time.Hour
	accountPurgeDelay       = 30 * 24 * time.Hour
	accountCallsPerHour     = 10 // per user, for each of the two POSTs
	accountExportBuildEvery = 5 * time.Second
	accountPurgeEvery       = time.Hour
)

// accountJobBatch is how many rows a job reads at a time; each run pages
// through every due row. A variable so a test can page by one.
var accountJobBatch = 100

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

// queryColumn returns the first column of every row query returns.
func queryColumn[T any](q dbExecer, query string, args ...interface{}) ([]T, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// eachID calls fn with every id query selects, page by page, so ids that keep
// failing never crowd out the ones after them. query takes the last id of the
// page before (its first "?", "" at the start) and the page size (its last),
// and must select ids greater than the first in ascending order.
func eachID(q dbExecer, query string, fn func(id string)) error {
	after := ""
	for {
		ids, err := queryColumn[string](q, query, after, accountJobBatch)
		if err != nil {
			return err
		}
		for _, id := range ids {
			fn(id)
		}
		if len(ids) < accountJobBatch {
			return nil
		}
		after = ids[len(ids)-1]
	}
}

// execForUser runs query with userID for every "?" in it.
func execForUser(q dbExecer, query, userID string) error {
	args := make([]interface{}, strings.Count(query, "?"))
	for i := range args {
		args[i] = userID
	}
	_, err := q.Exec(query, args...)
	return err
}

// refuseDeletedAccount answers 401 and returns true when userID has asked to
// delete their account. A request that signed in just before a delete
// committed calls it while holding the user's row lock, which it gets only
// after the delete, so it never writes to a deleted account.
func refuseDeletedAccount(w http.ResponseWriter, q dbExecer, userID string) bool {
	var deleted bool
	if err := q.QueryRow("SELECT EXISTS (SELECT 1 FROM account_deletions WHERE user_id = ?)", userID).Scan(&deleted); err != nil {
		dbError(w, err, "Failed to check your account")
		return true
	}
	if deleted {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Not logged in"})
	}
	return deleted
}

// deletedAccounts returns the accounts that asked to be deleted, for
// background jobs that must not write about them. A job that gets an error
// writes nothing this run.
func deletedAccounts(q dbExecer) (map[string]bool, error) {
	ids, err := queryColumn[string](q, "SELECT user_id FROM account_deletions")
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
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
		// it; only an expired one is replaced. An account that asked to be
		// deleted gets no file.
		if _, err := s.db.Exec(`INSERT INTO account_exports (user_id)
			SELECT ? WHERE NOT EXISTS (SELECT 1 FROM account_deletions WHERE user_id = ?)
			ON CONFLICT (user_id) DO UPDATE SET status = 'preparing', requested_at = NOW(), ready_at = NULL,
				expires_at = NULL, token = NULL, file_json = NULL, emailed_at = NULL
			WHERE account_exports.status = 'ready' AND account_exports.expires_at <= NOW()`,
			session.UserID, session.UserID); err != nil {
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
	token := r.URL.Query().Get("token")
	if !accountExportTokenRe.MatchString(token) {
		exportLinkGone(w)
		return
	}
	var file string
	err := s.db.QueryRow("SELECT file_json FROM account_exports WHERE token = ? AND status = 'ready' AND expires_at > NOW()", token).Scan(&file)
	if errors.Is(err, sql.ErrNoRows) {
		exportLinkGone(w)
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

// exportLinkGonePage answers an expired or unknown download link. An installed
// app opens the link with no address bar or back button, so it is a page that
// leads back into Groflo, not bare text.
const exportLinkGonePage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Groflo</title></head>
<body><p>This link has expired. Open Settings in Groflo to make a new file.</p><p><a href="/">Open Groflo</a></p></body></html>
`

func exportLinkGone(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
	w.Write([]byte(exportLinkGonePage))
}

// accountExportSQL builds the file for one user (its one "?") in one
// statement, so every section comes from the same snapshot. Each section reads
// only rows the user owns. Swaps are the ones the shopper saw: offers Penny
// made, accepts, and declines of an offered deal (a decline can name any deal,
// and other actions, such as an auction's losing bids, were never shown).
const accountExportSQL = `WITH me AS (SELECT * FROM users WHERE id = ?)
SELECT json_build_object(
	'exported_at', NOW(),
	'profile', (SELECT json_build_object('name', me.name, 'email', me.email, 'address', me.address,
		'joined', me.created_at, 'referral_code', me.referral_code, 'venmo_username', me.venmo_username) FROM me),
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
	'list_history', COALESCE((SELECT json_agg(json_build_object(
		'action', im.action, 'detail', im.detail, 'from', im.source, 'at', im.created_at) ORDER BY im.id)
		FROM item_modifications im JOIN me ON im.user_id = me.id
		JOIN list_items li ON li.id = im.item_id AND li.user_id = me.id), '[]'::json),
	'shopping_trips', COALESCE((SELECT json_agg(json_build_object(
		'date', st.trip_date, 'time', st.trip_time, 'label', st.time_label, 'planned_at', st.created_at) ORDER BY st.id)
		FROM shopping_trips st JOIN me ON st.user_id = me.id), '[]'::json),
	'store_order_history', COALESCE((SELECT json_agg(json_build_object(
		'store', d.store_name, 'department', d.department, 'trip_date', d.trip_date, 'at', d.checked_at) ORDER BY d.id)
		FROM department_order_events d JOIN me ON d.user_id = me.id), '[]'::json),
	'saved_lists', COALESCE((SELECT json_agg(json_build_object(
		'name', sl.name, 'store', sl.store_name, 'created_at', sl.created_at,
		'items', COALESCE((SELECT json_agg(json_build_object('name', si.name, 'brand', si.brand,
			'quantity', si.quantity, 'size', si.size, 'department', si.department, 'notes', si.notes) ORDER BY si.id)
			FROM saved_list_items si WHERE si.saved_list_id = sl.id), '[]'::json)) ORDER BY sl.id)
		FROM saved_lists sl JOIN me ON sl.user_id = me.id), '[]'::json),
	'swaps', COALESCE((SELECT json_agg(json_build_object(
		'action', se.action, 'brand', bd.offer_brand, 'product', bd.offer_product,
		'instead_of', bd.competitor_product, 'at', se.created_at) ORDER BY se.id)
		FROM swap_events se JOIN me ON se.user_id = me.id JOIN brand_deals bd ON bd.id = se.deal_id
		WHERE se.action IN ('offered', 'accepted') OR (se.action = 'declined' AND EXISTS (SELECT 1 FROM swap_events o
			WHERE o.user_id = se.user_id AND o.deal_id = se.deal_id AND o.action = 'offered' AND o.id < se.id))), '[]'::json),
	'rebates', COALESCE((SELECT json_agg(json_build_object(
		'amount_cents', sr.amount_cents, 'status', sr.status, 'brand', bd.offer_brand,
		'product', bd.offer_product, 'created_at', sr.created_at, 'verified_at', sr.verified_at,
		'issued_at', sr.issued_at) ORDER BY sr.id)
		FROM swap_rebates sr JOIN me ON sr.user_id = me.id JOIN brand_deals bd ON bd.id = sr.deal_id
		WHERE sr.status <> 'duplicate'), '[]'::json),
	'payouts', COALESCE((SELECT json_agg(json_build_object(
		'amount_cents', p.amount_cents, 'status', p.status, 'venmo_username', p.venmo_username,
		'requested_at', p.created_at, 'settled_at', p.settled_at) ORDER BY p.id)
		FROM payouts p JOIN me ON p.user_id = me.id), '[]'::json),
	'redemptions', COALESCE((SELECT json_agg(json_build_object(
		'points', rd.points, 'amount_cents', rd.amount_cents, 'status', rd.status, 'at', rd.created_at) ORDER BY rd.id)
		FROM redemptions rd JOIN me ON rd.user_id = me.id), '[]'::json),
	'receipts', COALESCE((SELECT json_agg(json_build_object(
		'store', r.store_name, 'store_address', r.store_address, 'date', r.transaction_date, 'time', r.transaction_time,
		'subtotal_cents', r.subtotal_cents, 'tax_cents', r.tax_cents, 'total_cents', r.total_cents,
		'items_found', r.items_found, 'items_matched', r.items_matched, 'status', r.status,
		'uploaded_at', r.created_at,
		'lines', COALESCE((SELECT json_agg(json_build_object('text', rl.raw_text, 'price_cents', rl.price_cents,
			'quantity', rl.quantity, 'read_as', rl.matched_name) ORDER BY rl.id)
			FROM receipt_line_items rl WHERE rl.receipt_id = r.id), '[]'::json)) ORDER BY r.id)
		FROM receipts r JOIN me ON r.user_id = me.id), '[]'::json),
	'feedback', json_build_object(
		'ratings', COALESCE((SELECT json_agg(json_build_object('score', n.score, 'comment', n.comment, 'at', n.created_at) ORDER BY n.id)
			FROM nps_responses n JOIN me ON n.user_id = me.id), '[]'::json),
		'problem_reports', COALESCE((SELECT json_agg(json_build_object('description', b.description, 'at', b.created_at) ORDER BY b.id)
			FROM bug_reports b JOIN me ON b.user_id = me.id), '[]'::json)),
	'learned_facts', COALESCE((SELECT json_agg(json_build_object(
		'fact', pl.key, 'value', pl.value, 'confidence', pl.confidence, 'updated_at', pl.updated_at) ORDER BY pl.key)
		FROM penny_learnings pl JOIN me ON pl.scope = 'user' AND pl.scope_id = me.id), '[]'::json),
	'brand_preferences', COALESCE((SELECT json_agg(json_build_object(
		'category', bp.product_category, 'brand', bp.brand, 'times_picked', bp.pick_count,
		'last_picked', bp.last_picked) ORDER BY bp.product_category)
		FROM brand_preferences bp JOIN me ON bp.user_id = me.id), '[]'::json)
)`

// exportEmail is a ready file's link, to email once every file of the run is
// built.
type exportEmail struct{ userID, email, token string }

// buildPendingExports writes the waiting files, then emails their links, and
// returns how many files it wrote.
func (s *Server) buildPendingExports() int {
	built, emails := s.buildWaitingExports()
	s.sendExportEmails(emails)
	return built
}

// buildWaitingExports writes every waiting file and returns how many, with the
// links to email. Each file is built in its own transaction that takes it with
// SKIP LOCKED, so several instances may run this at once, and a file that fails
// is left waiting for the next run without holding up the files after it.
func (s *Server) buildWaitingExports() (int, []exportEmail) {
	built := 0
	var emails []exportEmail
	err := eachID(s.db, `SELECT e.user_id FROM account_exports e WHERE e.status = 'preparing'
		AND NOT EXISTS (SELECT 1 FROM account_deletions d WHERE d.user_id = e.user_id)
		AND e.user_id > ? ORDER BY e.user_id LIMIT ?`, func(id string) {
		ok, email, err := s.buildExport(id)
		if err != nil {
			log.Printf("[account] building the data file of %s failed: %v", id, err)
			return
		}
		if ok {
			built++
		}
		if email != nil {
			emails = append(emails, *email)
		}
	})
	if err != nil {
		log.Printf("[account] listing waiting data files failed: %v", err)
	}
	return built, emails
}

// sendExportEmails emails each ready file's link, unless a delete has ended it
// since. Never retried: a second try could send a second email, and the link
// is in the app.
func (s *Server) sendExportEmails(emails []exportEmail) {
	for _, m := range emails {
		var live bool
		if err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM account_exports WHERE user_id = ? AND token = ? AND status = 'ready')
			AND NOT EXISTS (SELECT 1 FROM account_deletions WHERE user_id = ?)`, m.userID, m.token, m.userID).Scan(&live); err != nil || !live {
			continue
		}
		link := s.config.AppBaseURL + accountExportPath(m.token)
		lasts := "The link works for " + fullyFreeWindowText(accountExportTTL) + "."
		text := "Your Groflo data is ready. Download it here: " + link + "\n\n" + lasts
		page := `<p>Your Groflo data is ready.</p><p><a href="` + html.EscapeString(link) + `">Download your data</a></p><p>` + lasts + `</p>`
		if err := s.sendPrivateLinkEmail(m.email, "Your Groflo data is ready", text, page); err != nil {
			log.Printf("[account] data file email for user %s failed: %v", m.userID, err)
		}
	}
}

// buildExport builds userID's file if it is still waiting and nobody else
// holds it, and returns the link to email, if any.
func (s *Server) buildExport(userID string) (bool, *exportEmail, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, nil, err
	}
	defer tx.Rollback()
	var email string
	err = tx.QueryRow(`SELECT u.email FROM account_exports e JOIN users u ON u.id = e.user_id
		WHERE e.user_id = ? AND e.status = 'preparing'
		  AND NOT EXISTS (SELECT 1 FROM account_deletions d WHERE d.user_id = e.user_id)
		FOR UPDATE OF e SKIP LOCKED`, userID).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	var raw []byte
	if err := tx.QueryRow(accountExportSQL, userID).Scan(&raw); err != nil {
		return false, nil, err
	}
	var file bytes.Buffer
	if err := json.Indent(&file, raw, "", "  "); err != nil {
		return false, nil, err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return false, nil, err
	}
	token := hex.EncodeToString(b)
	// The email is claimed in the write that makes the file ready, so it goes
	// out at most once, even if this process stops before sending it.
	send := s.exportEmailed(email)
	if _, err := tx.Exec(`UPDATE account_exports SET status = 'ready', file_json = ?, token = ?, ready_at = NOW(),
		expires_at = NOW() + make_interval(secs => ?), emailed_at = CASE WHEN ? THEN NOW() END WHERE user_id = ?`,
		file.String(), token, accountExportTTL.Seconds(), send, userID); err != nil {
		return false, nil, err
	}
	if err := tx.Commit(); err != nil {
		return false, nil, err
	}
	if !send {
		return true, nil, nil
	}
	return true, &exportEmail{userID: userID, email: email, token: token}, nil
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

// accountHourly purges the deleted accounts that are due, gives back any brand
// hold a deleted account's ended rebate still has (a crash right after a delete
// can leave one), and clears expired files.
func (s *Server) accountHourly() {
	s.purgeDueAccounts()
	s.releaseDeletedAccountHolds("")
	s.clearExpiredExports()
}

// startAccountDataJobs builds waiting files every few seconds and runs
// accountHourly from boot and then hourly.
func (s *Server) startAccountDataJobs() {
	go tickLoop("accountExports", time.Tick(accountExportBuildEvery), func() { s.buildPendingExports() })
	safeGo("accountPurge", func() {
		safely("accountPurge", s.accountHourly)
		tickLoop("accountPurge", time.Tick(accountPurgeEvery), s.accountHourly)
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

// accountDeleteTerms reads userID's money through q and returns the delete
// alert's copy and the token that confirms exactly that alert for this
// account.
func accountDeleteTerms(q dbExecer, userID string) (notice, token string, err error) {
	var available, coming int
	if err := q.QueryRow(`SELECT COALESCE(SUM(CASE WHEN `+payableRebateSQL+` THEN sr.amount_cents END), 0),
		COALESCE(SUM(CASE WHEN `+payableRebateSQL+` THEN NULL ELSE sr.amount_cents END), 0)
		FROM swap_rebates sr WHERE sr.user_id = ? AND `+unpaidRebateSQL,
		rebateHoldCutoff(), rebateHoldCutoff(), userID).Scan(&available, &coming); err != nil {
		return "", "", err
	}
	notice = accountDeleteNotice(available, coming)
	sum := sha256.Sum256([]byte(userID + "\x00" + notice))
	return notice, hex.EncodeToString(sum[:16]), nil
}

// errDeleteTermsChanged: the alert the shopper confirmed no longer describes
// the signed-in account (its money changed, or another account signed in).
var errDeleteTermsChanged = errors.New("the confirmed delete alert is out of date")

// handleAccountDelete handles /api/account/delete. GET answers the delete
// alert's copy, written from the shopper's money as it stands, with a token
// for it. POST {"confirm": token} deletes the account, but only while that
// alert still holds for the signed-in account; otherwise 409.
func (s *Server) handleAccountDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodGet {
		notice, token, err := accountDeleteTerms(s.db, session.UserID)
		if err != nil {
			dbError(w, err, "Failed to load your account")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"notice": notice, "confirm": token})
		return
	}
	if s.accountRateLimited(w, "delete", session.UserID) {
		return
	}
	var req struct {
		Confirm string `json:"confirm"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Confirm == "" {
		writeBadRequest(w, "Confirm the delete first.")
		return
	}
	// Ending unpaid rebates releases brand holds, and money moves only while
	// its storage guards exist.
	if !s.moneyGuardsOK(w) {
		return
	}
	err := s.deleteAccount(session.UserID, req.Confirm)
	if errors.Is(err, errDeleteTermsChanged) {
		writeConflict(w, "Something changed. Open Delete my account again.")
		return
	}
	if err != nil {
		// The commit may have happened all the same: drop the cached sessions,
		// so the next request asks the database, which knows.
		s.sessions.ForgetCachedUser(session.UserID)
		dbError(w, err, "Failed to delete your account")
		return
	}
	// The sessions are gone from the database; drop the cached ones too.
	s.sessions.DeleteUserSessions(session.UserID)
	s.releaseDeletedAccountHolds(session.UserID)
	clearSessionCookie(w, s.config)
	log.Printf("[account] user %s deleted their account", session.UserID)
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true})
}

// deleteAccount records userID's deletion request and takes the account out
// of reach, in one transaction, if the alert confirmed by token still holds.
// A repeat (a double tap that got past sign-in before the first committed)
// only deletes sessions again.
func (s *Server) deleteAccount(userID, token string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The users row lock orders this after a concurrent delete, leave, join,
	// accept or Rally sign-in.
	var householdID int64
	if err := tx.QueryRow("SELECT COALESCE(household_id, 0) FROM users WHERE id = ? FOR UPDATE", userID).Scan(&householdID); err != nil {
		return err
	}
	var already bool
	if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM account_deletions WHERE user_id = ?)", userID).Scan(&already); err != nil {
		return err
	}
	if !already {
		if _, want, err := accountDeleteTerms(tx, userID); err != nil {
			return err
		} else if want != token {
			return errDeleteTermsChanged
		}
		// Due an hour early, so the hourly purge always runs within the 30 days
		// the alert and the privacy policy promise.
		if _, err := tx.Exec("INSERT INTO account_deletions (user_id, purge_after) VALUES (?, NOW() + make_interval(secs => ?)) ON CONFLICT (user_id) DO NOTHING",
			userID, (accountPurgeDelay - accountPurgeEvery).Seconds()); err != nil {
			return err
		}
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
		for _, q := range []string{
			// No Rally sign-in, inbound email or referral code reaches the
			// account again, and "Learn from my choices" is off, so nothing
			// learns about it.
			"UPDATE users SET clerk_user_id = NULL, email = '', referral_code = NULL, penny_autotune = 0 WHERE id = ?",
			"DELETE FROM auth_methods WHERE user_id = ?",
			"DELETE FROM account_exports WHERE user_id = ?",
			// Its share links stop opening, a housemate's link to its saved
			// list too, its devices get no more household nudges, and the
			// household no longer sees its trips or claims.
			"DELETE FROM shared_links WHERE user_id = ? OR saved_list_id IN (SELECT id FROM saved_lists WHERE user_id = ?)",
			"DELETE FROM push_subscriptions WHERE user_id = ?",
			"DELETE FROM shopping_trips WHERE user_id = ?",
			"UPDATE list_items SET claimed_by = NULL, claimed_at = NULL WHERE claimed_by = ?",
		} {
			if err := execForUser(tx, q, userID); err != nil {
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
// account is never paid. Their brand holds go back after the commit
// (releaseDeletedAccountHolds), and a fully_free reservation is freed by its
// own sweep, which releases any rebate no longer pending_purchase.
func endUnpaidRebates(tx dbExecer, userID string) error {
	// Lock them in id order first, the order a payout takes them, so the two
	// never deadlock.
	if _, err := tx.Exec(`SELECT sr.id FROM swap_rebates sr WHERE sr.user_id = ? AND `+unpaidRebateSQL+` ORDER BY sr.id FOR UPDATE`, userID); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE swap_rebates sr SET status = 'ended', ended_reason = 'account_deleted'
		WHERE sr.user_id = ? AND `+unpaidRebateSQL, userID)
	return err
}

// releaseDeletedAccountHolds gives back to the brands every hold still open
// for a rebate a deleted account will never be paid: userID's, or with ""
// every deleted account's. Each release is its own transaction, in the order
// the expiry sweep takes (deal, then balance), so it never deadlocks with an
// accept or a settlement. The hourly job runs it for every account, so a
// release that a crash missed is retried within the hour.
func (s *Server) releaseDeletedAccountHolds(userID string) {
	if !s.moneyGuardsOK(nil) {
		return
	}
	query := `SELECT h.swap_event_id FROM brand_transactions h
		JOIN swap_rebates sr ON sr.swap_event_id = h.swap_event_id
		WHERE sr.status = 'ended' AND sr.ended_reason = 'account_deleted' AND ` + openHoldSQL
	var args []interface{}
	if userID != "" {
		query += " AND sr.user_id = ?"
		args = append(args, userID)
	}
	events, err := queryColumn[int](s.db, query, args...)
	if err != nil {
		log.Printf("[account] listing the holds of deleted account %s failed: %v", userID, err)
		return
	}
	for _, ev := range events {
		tx, err := s.db.Begin()
		if err != nil {
			log.Printf("[account] releasing the hold of swap event %d failed: %v", ev, err)
			continue
		}
		if _, err = ledgerReleaseHold(tx, ev, false); err == nil {
			err = tx.Commit()
		}
		if err != nil {
			log.Printf("[account] releasing the hold of swap event %d failed: %v", ev, err)
		}
		tx.Rollback()
	}
}

// =============================================================================
// THE PURGE, WITHIN accountPurgeDelay OF THE REQUEST
// =============================================================================

// accountTombstone empties every users column that could name the person. The
// row stays because the kept money records point at it.
// Its settings and counts go back to neutral too, learning and the digest off.
// Only the id, creation date and money balances stay.
var accountTombstone = []string{
	"phone = NULL", "email = ''", "display_name = ''", "name = ''", "address = ''",
	"referral_code = NULL", "clerk_user_id = NULL", "household_id = NULL", "profile_photo = ''",
	"last_cleared_items = '[]'::jsonb", "onboarding_flags = '{}'::jsonb", "referral_source = ''",
	"referred_by = ''", "nps_dismissed_at = ''", "sms_consent_at = NULL", "sms_consent_ip = ''",
	"sms_consent_user_agent = ''", "last_email_reply_at = NULL", "venmo_username = ''",
	"penny_autotune = 0", "penny_deals = 0", "store_order_enabled = 0", "daily_digest_enabled = 0",
	"daily_digest_opted_in_at = NULL", "daily_digest_last_sent = NULL", "penny_brand_mode = DEFAULT",
	"penny_slider = DEFAULT", "name_source = DEFAULT", "login_count = 0", "deal_shown_count = 0",
	"deal_accept_count = 0", "last_active = NULL",
}

// accountPurgeSQL runs in order, in one transaction, when a deletion is due;
// each "?" takes the account's id. It deletes what the account made, said or
// taught Penny, then empties its users row. It keeps the records brand
// settlement, brand reports and payouts need: every swap event (brand reports
// count offers and declines as well as accepts), rebates, payouts and
// redemptions, and the receipt claims for which money moved (the brand paid or
// the shopper was paid) with the store, date and matching lines of the
// receipts they rest on.
var accountPurgeSQL = []string{
	// The list and what hangs off it.
	"DELETE FROM item_modifications WHERE user_id = ?",
	"DELETE FROM list_item_ops WHERE user_id = ?",  // Store Mode check-off replay guard (who checked what)
	"DELETE FROM photo_captures WHERE user_id = ?", // list-photo replay guard (receipt_trips.go)
	"DELETE FROM list_items WHERE user_id = ?",
	"UPDATE list_items SET claimed_by = NULL, claimed_at = NULL WHERE claimed_by = ?",
	"UPDATE list_items SET checked_by = NULL WHERE checked_by = ?",
	"DELETE FROM shared_links WHERE user_id = ? OR saved_list_id IN (SELECT id FROM saved_lists WHERE user_id = ?)",
	"DELETE FROM saved_lists WHERE user_id = ?",
	"DELETE FROM shopping_trips WHERE user_id = ?",
	// Its swaps' trip snapshots, then the trips it saved that no housemate's
	// swap rests on (receipt_trips.go); a trip that holds one stays, naming
	// the emptied row.
	"DELETE FROM trip_swaps WHERE rebate_user_id = ?",
	"DELETE FROM trips t WHERE t.user_id = ? AND NOT EXISTS (SELECT 1 FROM trip_swaps ts WHERE ts.trip_id = t.id)",
	// Receipt proof that moved no money, and what Penny kept about swaps.
	"DELETE FROM swap_suppressions WHERE user_id = ?",
	"DELETE FROM swap_propagations WHERE source_user_id = ? OR adopter_user_id = ?",
	`DELETE FROM swap_claims c WHERE c.user_id = ?
		AND NOT EXISTS (SELECT 1 FROM brand_transactions bt WHERE bt.swap_event_id = c.swap_event_id AND bt.type = 'rebate_paid')
		AND NOT EXISTS (SELECT 1 FROM swap_rebates sr WHERE sr.swap_event_id = c.swap_event_id AND sr.status IN ('issued', 'paid'))`,
	// A kept receipt keeps the claimed line, a BOGO's further boxes, and
	// every line that matches the claim's deal the way the fully_free
	// settlement prices it (the cheapest such line), so the price charged
	// stays provable.
	`DELETE FROM receipt_line_items li USING receipts r WHERE li.receipt_id = r.id AND r.user_id = ?
		AND NOT EXISTS (SELECT 1 FROM swap_claims c WHERE c.line_item_id = li.id OR c.id = li.unit_of_claim_id)
		AND NOT EXISTS (SELECT 1 FROM swap_claims c JOIN brand_deals bd ON bd.id = c.deal_id
			WHERE c.receipt_id = li.receipt_id AND li.confidence IN ('high', 'medium') AND li.matched_name <> '' AND li.price_cents > 0
			  AND ((btrim(bd.offer_product) <> '' AND strpos(lower(li.matched_name), lower(btrim(bd.offer_product))) > 0)
			    OR (btrim(bd.offer_brand) <> '' AND strpos(lower(li.matched_name), lower(btrim(bd.offer_brand))) > 0)))`,
	// The photo fingerprints of the receipts that go (receipt_images), so
	// only a kept receipt's stays.
	"DELETE FROM receipt_images ri USING receipts r WHERE ri.receipt_id = r.id AND r.user_id = ? AND NOT EXISTS (SELECT 1 FROM swap_claims c WHERE c.receipt_id = r.id)",
	"DELETE FROM receipts r WHERE r.user_id = ? AND NOT EXISTS (SELECT 1 FROM swap_claims c WHERE c.receipt_id = r.id)",
	// A kept receipt keeps its store and date, and its photo's fingerprint so
	// it cannot be used twice; not where the store is or what the basket cost.
	"UPDATE receipts SET store_address = '', transaction_time = '', subtotal_cents = 0, tax_cents = 0, total_cents = 0 WHERE user_id = ?",
	"DELETE FROM receipt_uploads WHERE user_id = ?",
	"UPDATE swap_rebates SET attachment_path = '' WHERE user_id = ? AND attachment_path <> ''",
	// A settled payout keeps its amount, not where it went.
	"UPDATE payouts SET venmo_username = '' WHERE user_id = ? AND status <> 'sending'",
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
	"DELETE FROM push_subscriptions WHERE user_id = ?",
	"DELETE FROM household_nudges WHERE sender_id = ? OR recipient_id = ?",
	"DELETE FROM account_merges WHERE surviving_user = ? OR merged_user = ?",
	"DELETE FROM household_members WHERE user_id = ?",
	"DELETE FROM invites WHERE created_by = ?",
	"DELETE FROM referrals WHERE referrer_id = ? OR referred_id = ?",
	"DELETE FROM account_exports WHERE user_id = ?",
	"UPDATE users SET " + strings.Join(accountTombstone, ", ") + " WHERE id = ?",
}

// purgeDueAccounts purges the accounts whose deletion is due and returns how
// many it purged. Each account is purged in its own transaction that takes it
// with SKIP LOCKED; one that fails is left due for the next run without
// holding up the accounts after it.
func (s *Server) purgeDueAccounts() int {
	// Ending rebates moves brand money: only while its guards exist.
	if !s.moneyGuardsOK(nil) {
		return 0
	}
	purged := 0
	err := eachID(s.db, `SELECT user_id FROM account_deletions WHERE purged_at IS NULL AND purge_after <= NOW()
		AND user_id > ? ORDER BY user_id LIMIT ?`, func(id string) {
		ok, err := s.purgeAccount(id)
		if err != nil {
			log.Printf("[account] purging deleted account %s failed: %v", id, err)
			return
		}
		if ok {
			purged++
		}
	})
	if err != nil {
		log.Printf("[account] listing due deletions failed: %v", err)
	}
	return purged
}

func (s *Server) purgeAccount(userID string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var due bool
	err = tx.QueryRow(`SELECT TRUE FROM account_deletions WHERE user_id = ? AND purged_at IS NULL AND purge_after <= NOW()
		FOR UPDATE SKIP LOCKED`, userID).Scan(&due)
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
	rebates, err := queryColumn[string](tx, "SELECT CAST(id AS TEXT) FROM swap_rebates WHERE user_id = ?", userID)
	if err != nil {
		return false, err
	}
	for _, q := range accountPurgeSQL {
		if err := execForUser(tx, q, userID); err != nil {
			return false, fmt.Errorf("%s: %w", q, err)
		}
	}
	// The uploads go before the purge is recorded: if they cannot, the purge
	// rolls back and the next run tries again.
	if err := removeEarningsAttachments(rebates); err != nil {
		return false, err
	}
	if _, err := tx.Exec("UPDATE account_deletions SET purged_at = NOW() WHERE user_id = ?", userID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	s.releaseDeletedAccountHolds(userID)
	log.Printf("[account] purged the data of deleted account %s", userID)
	return true, nil
}

// removeEarningsAttachments deletes every file uploaded for these rebates. The
// upload names each one rebate_<id>_<time>, so a file a later upload replaced
// goes too. A file already gone is fine; any other failure is an error.
func removeEarningsAttachments(rebateIDs []string) error {
	if len(rebateIDs) == 0 {
		return nil
	}
	entries, err := os.ReadDir(earningsAttachmentsDir)
	if os.IsNotExist(err) {
		return nil // no folder: nothing was ever uploaded here
	}
	if err != nil {
		return fmt.Errorf("reading the earnings uploads: %w", err)
	}
	mine := make(map[string]bool, len(rebateIDs))
	for _, id := range rebateIDs {
		mine[id] = true
	}
	for _, e := range entries {
		parts := strings.SplitN(e.Name(), "_", 3)
		if len(parts) != 3 || parts[0] != "rebate" || !mine[parts[1]] {
			continue
		}
		if err := os.Remove(filepath.Join(earningsAttachmentsDir, e.Name())); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("removing an earnings upload: %w", err)
		}
	}
	return nil
}
