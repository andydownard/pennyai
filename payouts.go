package main

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Payouts (build requirement 3). A payout groups a shopper's verified, due
// rebates. assignPayout is the one path that creates one: the shopper's
// Cash out and the admin's payout POST both call it. A payout is 'sending'
// until an admin records the Venmo transfer reference ('paid', and only then
// are its rebates 'paid') or records that the transfer failed ('failed', and
// its rebates return to their earlier payable status, once). There is no
// Venmo API: the admin sends the money in Venmo and records the result here.

const (
	payoutSending = "sending"
	payoutPaid    = "paid"
	payoutFailed  = "failed"
)

var (
	// errNothingToPay: the user has no verified, due rebate to assign.
	errNothingToPay = errors.New("nothing to pay")
	// errPayoutMismatch: the due rebates differ from what the caller saw.
	errPayoutMismatch = errors.New("payout list changed")
	// errNoVenmo: the user has saved no Venmo username, so there is nowhere
	// to send the money.
	errNoVenmo = errors.New("no Venmo username")
)

// isUniqueViolation reports a PostgreSQL unique_violation (23505).
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// payoutAssignment is what assignPayout did.
type payoutAssignment struct {
	PayoutID      int64
	RebateCount   int64
	TotalCents    int64
	VenmoUsername string
}

// venmoUsernameRe: Venmo usernames are 5 to 30 letters, digits, hyphens or
// underscores. venmoHasLetter keeps an all-digit (phone-like) value out:
// Groflo never stores phone numbers.
var (
	venmoUsernameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{5,30}$`)
	venmoHasLetter  = regexp.MustCompile(`[A-Za-z]`)
)

// normalizeVenmoUsername trims spaces and one leading '@' and checks the
// format. It returns the username without '@'.
func normalizeVenmoUsername(raw string) (string, error) {
	u := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if !venmoUsernameRe.MatchString(u) || !venmoHasLetter.MatchString(u) {
		return "", errors.New("Enter your Venmo username: 5 to 30 letters, numbers, - or _. Not a phone number.")
	}
	return u, nil
}

// assignPayout, inside tx, assigns userID's verified, due rebates to a new
// 'sending' payout. With rebateIDs it assigns exactly those (all must be the
// user's and due), else every due rebate. expectedTotal, when given, must
// equal the sum. The rows are locked FOR UPDATE and flipped with a
// conditional UPDATE, so a concurrent call waits, then finds them taken:
// no rebate is ever in two payouts. requestedBy records who asked.
func assignPayout(tx *PGTx, userID string, rebateIDs []int64, expectedTotal *int64, requestedBy string) (payoutAssignment, error) {
	var out payoutAssignment
	sel := "SELECT sr.id, sr.amount_cents FROM swap_rebates sr WHERE sr.user_id = ? AND sr.payout_id IS NULL AND " + payableRebateSQL
	args := []interface{}{userID, rebateHoldCutoff()}
	if len(rebateIDs) > 0 {
		sel += " AND sr.id IN (" + placeholders(len(rebateIDs)) + ")"
		for _, id := range rebateIDs {
			args = append(args, id)
		}
	}
	sel += " ORDER BY sr.id FOR UPDATE"
	rows, err := tx.Query(sel, args...)
	if err != nil {
		return out, err
	}
	var ids []interface{}
	for rows.Next() {
		var id, amount int64
		if err := rows.Scan(&id, &amount); err != nil {
			rows.Close()
			return out, err
		}
		ids = append(ids, id)
		out.TotalCents += amount
	}
	rowsErr := rows.Err()
	rows.Close()
	if rowsErr != nil {
		return out, rowsErr
	}
	if (len(rebateIDs) > 0 && len(ids) != len(rebateIDs)) || (expectedTotal != nil && *expectedTotal != out.TotalCents && len(ids) > 0) {
		return out, errPayoutMismatch
	}
	if len(ids) == 0 {
		return out, errNothingToPay
	}

	if err := tx.QueryRow("SELECT COALESCE(venmo_username,'') FROM users WHERE id = ?", userID).Scan(&out.VenmoUsername); err != nil {
		return out, err
	}
	if out.VenmoUsername == "" {
		return out, errNoVenmo
	}
	if err := tx.QueryRow(`INSERT INTO payouts (user_id, amount_cents, venmo_username, status, requested_by)
		VALUES (?, ?, ?, 'sending', ?) RETURNING id`, userID, out.TotalCents, out.VenmoUsername, requestedBy).Scan(&out.PayoutID); err != nil {
		return out, err
	}
	// issued_by keeps the admin audit trail (REB-8); a shopper's own cash out
	// leaves it empty.
	issuedBy := ""
	if requestedBy != "shopper" {
		issuedBy = requestedBy
	}
	upd := "UPDATE swap_rebates sr SET status = 'issued', pre_payout_status = sr.status, payout_id = ?, issued_at = NOW(), issued_by = ? " +
		"WHERE sr.user_id = ? AND sr.payout_id IS NULL AND " + payableRebateSQL + " AND sr.id IN (" + placeholders(len(ids)) + ")"
	updArgs := append([]interface{}{out.PayoutID, issuedBy, userID, rebateHoldCutoff()}, ids...)
	res, err := tx.Exec(upd, updArgs...)
	if err != nil {
		return out, err
	}
	out.RebateCount, _ = res.RowsAffected()
	if out.RebateCount != int64(len(ids)) {
		return out, errPayoutMismatch
	}
	return out, nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// cashOutLimiter caps a shopper's Cash out requests.
var cashOutLimiter sync.Map

type cashOutKey struct {
	srv    *Server
	userID string
}

const (
	cashOutWindow = time.Hour
	cashOutMax    = 10
)

// handleCashOut handles POST /api/earnings/cashout. Body (all optional):
// venmo_username (required the first time; saved for later cash outs) and
// expected_total_cents (the amount the shopper saw; 409 if it changed).
// It assigns every verified, due rebate to a new 'sending' payout. Calling
// again with nothing new due returns the open payout (200), so a double tap
// never makes a second payout.
func (s *Server) handleCashOut(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if checkRateLimitBucket(&cashOutLimiter, cashOutKey{s, session.UserID}, cashOutWindow, cashOutMax) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many tries. Try again later."})
		return
	}
	var req struct {
		VenmoUsername      *string `json:"venmo_username"`
		ExpectedTotalCents *int64  `json:"expected_total_cents"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Cash out failed")
		return
	}
	defer tx.Rollback()

	if req.VenmoUsername != nil {
		u, err := normalizeVenmoUsername(*req.VenmoUsername)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error(), "code": "venmo_invalid"})
			return
		}
		if _, err := tx.Exec("UPDATE users SET venmo_username = ? WHERE id = ?", u, session.UserID); err != nil {
			dbError(w, err, "Cash out failed")
			return
		}
		// A fixed username also redirects a payout not yet sent.
		if _, err := tx.Exec("UPDATE payouts SET venmo_username = ? WHERE user_id = ? AND status = 'sending'", u, session.UserID); err != nil {
			dbError(w, err, "Cash out failed")
			return
		}
	} else {
		var saved string
		if err := tx.QueryRow("SELECT COALESCE(venmo_username,'') FROM users WHERE id = ?", session.UserID).Scan(&saved); err != nil {
			dbError(w, err, "Cash out failed")
			return
		}
		if saved == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Where should we send it? Add your Venmo username.", "code": "venmo_required"})
			return
		}
	}

	a, err := assignPayout(tx, session.UserID, nil, req.ExpectedTotalCents, "shopper")
	switch {
	case errors.Is(err, errPayoutMismatch):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Your balance changed. Check it and try again."})
		return
	case errors.Is(err, errNoVenmo):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Where should we send it? Add your Venmo username.", "code": "venmo_required"})
		return
	case errors.Is(err, errNothingToPay):
		// Nothing new is due. A payout already on its way answers the repeat.
		var open payoutAssignment
		qerr := tx.QueryRow(`SELECT id, amount_cents, venmo_username FROM payouts
			WHERE user_id = ? AND status = 'sending' ORDER BY id DESC LIMIT 1`, session.UserID).
			Scan(&open.PayoutID, &open.TotalCents, &open.VenmoUsername)
		if qerr == sql.ErrNoRows {
			if err := tx.Commit(); err != nil { // keeps a username the shopper just typed
				dbError(w, err, "Cash out failed")
				return
			}
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Nothing to cash out right now."})
			return
		}
		if qerr != nil {
			dbError(w, qerr, "Cash out failed")
			return
		}
		if err := tx.Commit(); err != nil { // keeps a username fix
			dbError(w, err, "Cash out failed")
			return
		}
		writeCashOut(w, open)
		return
	case err != nil:
		dbError(w, err, "Cash out failed")
		return
	}
	if err := tx.Commit(); err != nil {
		dbError(w, err, "Cash out failed")
		return
	}
	log.Printf("[payouts] user %s cash out: payout %d, %d rebates, %d cents", session.UserID, a.PayoutID, a.RebateCount, a.TotalCents)
	writeCashOut(w, a)
}

func writeCashOut(w http.ResponseWriter, a payoutAssignment) {
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"payout_id":      a.PayoutID,
		"status":         payoutSending,
		"total_cents":    a.TotalCents,
		"venmo_username": a.VenmoUsername,
	})
}

// handlePayoutSeen handles POST /api/earnings/payouts/{id}/seen: Penny said
// "Your $X is in Venmo." for this paid payout, so she does not say it again.
func (s *Server) handlePayoutSeen(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	idStr := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/earnings/payouts/"), "/seen")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		writeBadRequest(w, "Invalid payout id")
		return
	}
	var exists bool
	if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM payouts WHERE id = ? AND user_id = ? AND status = 'paid')", id, session.UserID).Scan(&exists); err != nil {
		dbError(w, err, "Failed to save")
		return
	}
	if !exists {
		writeNotFound(w, "Payout not found")
		return
	}
	if _, err := s.db.Exec("UPDATE payouts SET celebrated_at = NOW() WHERE id = ? AND user_id = ? AND celebrated_at IS NULL", id, session.UserID); err != nil {
		dbError(w, err, "Failed to save")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

// handleAdminPayoutAction routes the admin's payout follow-ups:
// GET /api/admin/payouts/open lists 'sending' payouts with the Venmo
// username to send to; POST /api/admin/payouts/{id}/sent {transfer_ref}
// records the Venmo transfer and marks the payout and its rebates paid;
// POST /api/admin/payouts/{id}/failed {reason} returns the money to the
// shopper's balance. Each transition happens once: repeats are answered
// without a second change.
func (s *Server) handleAdminPayoutAction(w http.ResponseWriter, r *http.Request) {
	admin, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/admin/payouts/")
	if rest == "open" {
		if !requireMethod(w, r, http.MethodGet) {
			return
		}
		s.listOpenPayouts(w)
		return
	}
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || (parts[1] != "sent" && parts[1] != "failed") {
		writeNotFound(w, "Not found")
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		writeBadRequest(w, "Invalid payout id")
		return
	}
	if checkRateLimitBucket(&adminPayoutLimiter, adminPayoutKey{s, admin.UserID}, adminPayoutWindow, adminPayoutMax) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many payout requests. Try again later."})
		return
	}
	var req struct {
		TransferRef string `json:"transfer_ref"`
		Reason      string `json:"reason"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if parts[1] == "sent" {
		s.markPayoutSent(w, admin.UserID, id, strings.TrimSpace(req.TransferRef))
	} else {
		s.markPayoutFailed(w, admin.UserID, id, strings.TrimSpace(req.Reason))
	}
}

func (s *Server) listOpenPayouts(w http.ResponseWriter) {
	rows, err := s.db.Query(`SELECT p.id, p.user_id, COALESCE(u.name,''), COALESCE(u.email,''), p.amount_cents,
		       p.venmo_username, p.created_at,
		       (SELECT COUNT(*) FROM swap_rebates sr WHERE sr.payout_id = p.id)
		FROM payouts p JOIN users u ON u.id = p.user_id
		WHERE p.status = 'sending' ORDER BY p.id`)
	if err != nil {
		dbError(w, err, "Failed to load payouts")
		return
	}
	defer rows.Close()
	type openPayout struct {
		ID            int64  `json:"id"`
		UserID        string `json:"user_id"`
		Name          string `json:"name"`
		Email         string `json:"email"`
		AmountCents   int64  `json:"amount_cents"`
		VenmoUsername string `json:"venmo_username"`
		CreatedAt     string `json:"created_at"`
		RebateCount   int    `json:"rebate_count"`
	}
	out := []openPayout{}
	for rows.Next() {
		var p openPayout
		if err := rows.Scan(&p.ID, &p.UserID, &p.Name, &p.Email, &p.AmountCents, &p.VenmoUsername, &p.CreatedAt, &p.RebateCount); err != nil {
			log.Printf("[payouts] scan error: %v", err)
			continue
		}
		out = append(out, p)
	}
	writeJSON(w, http.StatusOK, out)
}

// payoutState reads a payout's status and transfer reference inside tx,
// locking the row. found is false when there is no such payout.
func payoutState(tx *PGTx, id int64) (status, ref string, found bool, err error) {
	err = tx.QueryRow("SELECT status, transfer_ref FROM payouts WHERE id = ? FOR UPDATE", id).Scan(&status, &ref)
	if err == sql.ErrNoRows {
		return "", "", false, nil
	}
	return status, ref, err == nil, err
}

func (s *Server) markPayoutSent(w http.ResponseWriter, adminID string, id int64, ref string) {
	if ref == "" || len(ref) > 100 {
		writeBadRequest(w, "transfer_ref is required (the Venmo transfer id, at most 100 characters)")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	defer tx.Rollback()
	status, curRef, found, err := payoutState(tx, id)
	if err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	if !found {
		writeNotFound(w, "Payout not found")
		return
	}
	if status == payoutPaid && curRef == ref {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "status": payoutPaid})
		return
	}
	if status != payoutSending {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "This payout is already " + status + "."})
		return
	}
	var taken bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM payouts WHERE transfer_ref = ? AND id <> ?)", ref, id).Scan(&taken); err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	if taken {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "That transfer id is already recorded on another payout."})
		return
	}
	if _, err := tx.Exec(`UPDATE payouts SET status = 'paid', transfer_ref = ?, settled_at = NOW(), settled_by = ?
		WHERE id = ? AND status = 'sending'`, ref, adminID, id); err != nil {
		if isUniqueViolation(err) { // a concurrent call recorded this ref on another payout
			writeJSON(w, http.StatusConflict, map[string]string{"error": "That transfer id is already recorded on another payout."})
			return
		}
		dbError(w, err, "Failed to update payout")
		return
	}
	res, err := tx.Exec("UPDATE swap_rebates SET status = 'paid', paid_at = NOW() WHERE payout_id = ? AND status = 'issued'", id)
	if err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	log.Printf("[payouts] admin %s marked payout %d sent (%d rebates)", adminID, id, n)
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "status": payoutPaid, "updated": n})
}

func (s *Server) markPayoutFailed(w http.ResponseWriter, adminID string, id int64, reason string) {
	if len(reason) > 300 {
		reason = reason[:300]
	}
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	defer tx.Rollback()
	status, _, found, err := payoutState(tx, id)
	if err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	if !found {
		writeNotFound(w, "Payout not found")
		return
	}
	if status == payoutFailed {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "status": payoutFailed})
		return
	}
	if status != payoutSending {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "This payout is already " + status + "."})
		return
	}
	if _, err := tx.Exec(`UPDATE payouts SET status = 'failed', failure_reason = ?, settled_at = NOW(), settled_by = ?
		WHERE id = ? AND status = 'sending'`, reason, adminID, id); err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	// Return each rebate to the payable status it had before the payout.
	res, err := tx.Exec(`UPDATE swap_rebates SET status = pre_payout_status, pre_payout_status = '', payout_id = NULL,
		issued_at = NULL, issued_by = '' WHERE payout_id = ? AND status = 'issued' AND pre_payout_status <> ''`, id)
	if err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	log.Printf("[payouts] admin %s marked payout %d failed; %d rebates back to available", adminID, id, n)
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "status": payoutFailed, "updated": n})
}

// payoutSummary is the shopper's latest payout and the one Penny celebrates.
type payoutSummary struct {
	PayoutID      int64  `json:"payout_id"`
	Status        string `json:"status"`
	AmountCents   int64  `json:"amount_cents"`
	VenmoUsername string `json:"venmo_username"`
	CreatedAt     string `json:"created_at"`
	SettledAt     string `json:"settled_at"`
}

// loadPayoutSummaries returns the user's latest payout and, when one is paid
// and Penny has not yet said so, the oldest such payout.
func loadPayoutSummaries(db *PGDB, userID string) (last, celebrate *payoutSummary) {
	const cols = "id, status, amount_cents, venmo_username, created_at, settled_at"
	scan := func(q string) *payoutSummary {
		var p payoutSummary
		var settled sql.NullString
		if err := db.QueryRow(q, userID).Scan(&p.PayoutID, &p.Status, &p.AmountCents, &p.VenmoUsername, &p.CreatedAt, &settled); err != nil {
			if err != sql.ErrNoRows {
				log.Printf("[payouts] summary: %v", err)
			}
			return nil
		}
		p.SettledAt = settled.String
		return &p
	}
	last = scan("SELECT " + cols + " FROM payouts WHERE user_id = ? ORDER BY id DESC LIMIT 1")
	celebrate = scan("SELECT " + cols + " FROM payouts WHERE user_id = ? AND status = 'paid' AND celebrated_at IS NULL ORDER BY id LIMIT 1")
	return last, celebrate
}

// rebateAvailableOnSQL is when a verified rebate (alias sr) becomes due:
// the verified claim's hold for a 'pending' rebate, or verified_at plus the
// hold for a 'verified' (fully_free) one. NULL when no receipt proved it yet.
var rebateAvailableOnSQL = fmt.Sprintf(`CASE WHEN sr.status = 'verified' AND sr.verified_at IS NOT NULL
	THEN sr.verified_at + INTERVAL '%d days'
	ELSE (SELECT MIN(sc.payout_held_until) FROM swap_claims sc WHERE sc.swap_event_id = sr.swap_event_id
		AND sc.user_id = sr.user_id AND sc.status = 'verified') END`, rebateHoldDays)
