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
// Cash out and the admin's Start payout both call it. A payout is 'sending'
// until an admin, who first claims it so no two admins send the same money,
// records the Venmo transaction id ('paid', and only then are its rebates
// 'paid') or records that the transfer failed ('failed', and its rebates
// return to their earlier payable status, once). There is no Venmo API: the
// admin sends the money in Venmo and records the result here.

const (
	payoutSending = "sending"
	payoutPaid    = "paid"
	payoutFailed  = "failed"
)

// payoutClaimTTL is how long an admin's claim on a payout keeps other admins
// from marking it. An expired claim can be taken over.
const payoutClaimTTL = 30 * time.Minute

// claimActiveSQL is true for a payouts row (alias p) whose claim has not
// expired.
var claimActiveSQL = fmt.Sprintf("(p.sending_by <> '' AND p.claimed_at > NOW() - INTERVAL '%d minutes')", int(payoutClaimTTL/time.Minute))

var (
	// errNothingToPay: the user has no verified, due rebate to assign.
	errNothingToPay = errors.New("nothing to pay")
	// errPayoutMismatch: the due rebates differ from what the caller saw.
	errPayoutMismatch = errors.New("payout list changed")
	// errNoVenmo: the user has saved no Venmo username, so there is nowhere
	// to send the money.
	errNoVenmo = errors.New("no Venmo username")
	// errDestinationChanged: the saved username is not the one the caller
	// confirmed (a stale page).
	errDestinationChanged = errors.New("Venmo username changed")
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
	Status        string
}

// payoutRequest is one call to assignPayout.
type payoutRequest struct {
	UserID        string
	RebateIDs     []int64 // exactly these, when given
	ExpectedTotal *int64  // must equal the sum, when given
	RequestedBy   string  // "shopper" or the admin's user id
	Destination   string  // the Venmo username the caller confirmed
	IdemKey       string  // the shopper's cash-out key, stored on the payout
}

// Venmo usernames are 5 to 30 letters, digits, hyphens or underscores.
// Groflo never stores phone numbers, so a value with 7 or more digits and at
// most 2 letters (a phone number with separators or an extension) is refused.
var venmoUsernameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{5,30}$`)

// normalizeVenmoUsername trims spaces and one leading '@' and checks the
// format. It returns the username without '@'.
func normalizeVenmoUsername(raw string) (string, error) {
	u := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	letters, digits := 0, 0
	for _, c := range u {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			letters++
		}
	}
	if !venmoUsernameRe.MatchString(u) || letters == 0 || (digits >= 7 && letters <= 2) {
		return "", errors.New("Enter your Venmo username: 5 to 30 letters, numbers, - or _. Not a phone number.")
	}
	return u, nil
}

// transferRefRe: a Venmo transaction id is a long number (19 digits today).
// 16 or more digits can never be a phone number (15 at most).
var transferRefRe = regexp.MustCompile(`^[0-9]{16,30}$`)

// payoutFailureReasons is the fixed list an admin picks from. No free text,
// so nothing personal (a phone number) is stored.
var payoutFailureReasons = map[string]bool{
	"username_not_found": true,
	"payment_declined":   true,
	"returned":           true,
	"other":              true,
}

// idemKeyRe is the shopper's cash-out key: one per Cash out attempt.
var idemKeyRe = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// assignPayout, inside tx, assigns the user's verified, due rebates to a new
// 'sending' payout to req.Destination, which must be the user's saved Venmo
// username. With RebateIDs it assigns exactly those (all must be the user's
// and due), else every due rebate. ExpectedTotal, when given, must equal the
// sum. The rows are locked FOR UPDATE and flipped with a conditional UPDATE,
// so a concurrent call waits, then finds them taken: no rebate is ever in two
// payouts.
func assignPayout(tx *PGTx, req payoutRequest) (payoutAssignment, error) {
	out := payoutAssignment{Status: payoutSending}

	sel := "SELECT sr.id, sr.amount_cents FROM swap_rebates sr WHERE sr.user_id = ? AND sr.payout_id IS NULL AND " + payableRebateSQL
	args := []interface{}{req.UserID, rebateHoldCutoff()}
	if len(req.RebateIDs) > 0 {
		sel += " AND sr.id IN (" + placeholders(len(req.RebateIDs)) + ")"
		for _, id := range req.RebateIDs {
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
	if (len(req.RebateIDs) > 0 && len(ids) != len(req.RebateIDs)) || (req.ExpectedTotal != nil && *req.ExpectedTotal != out.TotalCents && len(ids) > 0) {
		return out, errPayoutMismatch
	}
	if len(ids) == 0 {
		return out, errNothingToPay
	}
	// The destination is checked after the rows are locked, so it is the
	// username saved when the money leaves the balance.
	if err := tx.QueryRow("SELECT COALESCE(venmo_username,'') FROM users WHERE id = ?", req.UserID).Scan(&out.VenmoUsername); err != nil {
		return out, err
	}
	if out.VenmoUsername == "" {
		return out, errNoVenmo
	}
	if strings.TrimPrefix(strings.TrimSpace(req.Destination), "@") != out.VenmoUsername {
		return out, errDestinationChanged
	}

	if err := tx.QueryRow(`INSERT INTO payouts (user_id, amount_cents, venmo_username, status, requested_by, idempotency_key)
		VALUES (?, ?, ?, 'sending', ?, ?) RETURNING id`, req.UserID, out.TotalCents, out.VenmoUsername, req.RequestedBy, req.IdemKey).Scan(&out.PayoutID); err != nil {
		return out, err
	}
	// issued_by keeps the admin audit trail (REB-8); a shopper's own cash out
	// leaves it empty.
	issuedBy := ""
	if req.RequestedBy != "shopper" {
		issuedBy = req.RequestedBy
	}
	upd := "UPDATE swap_rebates sr SET status = 'issued', pre_payout_status = sr.status, payout_id = ?, issued_at = NOW(), issued_by = ? " +
		"WHERE sr.user_id = ? AND sr.payout_id IS NULL AND " + payableRebateSQL + " AND sr.id IN (" + placeholders(len(ids)) + ")"
	updArgs := append([]interface{}{out.PayoutID, issuedBy, req.UserID, rebateHoldCutoff()}, ids...)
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

// handleCashOut handles POST /api/earnings/cashout. Body:
//   - idempotency_key (required): one per Cash out attempt. A repeat with the
//     same key returns that attempt's payout in whatever state it is now
//     (even 'failed'), and never starts another.
//   - venmo_username: the username typed in "Where should we send it?". It
//     is saved (and redirects a payout still sending) and is the destination.
//   - confirm_venmo_username: otherwise, the saved username the page showed.
//     409 if the saved one changed since.
//   - expected_total_cents: the amount the shopper saw; 409 if it changed.
//
// It assigns every verified, due rebate to a new 'sending' payout. With
// nothing new due, an open payout answers (200), so a double tap never makes
// a second payout.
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
		IdempotencyKey       string  `json:"idempotency_key"`
		VenmoUsername        *string `json:"venmo_username"`
		ConfirmVenmoUsername string  `json:"confirm_venmo_username"`
		ExpectedTotalCents   *int64  `json:"expected_total_cents"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if !idemKeyRe.MatchString(req.IdempotencyKey) {
		writeBadRequest(w, "idempotency_key is required (8 to 64 letters, digits or -)")
		return
	}

	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Cash out failed")
		return
	}
	defer tx.Rollback()

	// The same attempt again: answer with its payout, whatever happened to it.
	var prior payoutAssignment
	err = tx.QueryRow(`SELECT id, amount_cents, venmo_username, status FROM payouts WHERE user_id = ? AND idempotency_key = ?`,
		session.UserID, req.IdempotencyKey).Scan(&prior.PayoutID, &prior.TotalCents, &prior.VenmoUsername, &prior.Status)
	if err == nil {
		writeCashOut(w, prior)
		return
	}
	if err != sql.ErrNoRows {
		dbError(w, err, "Cash out failed")
		return
	}

	dest := req.ConfirmVenmoUsername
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
		dest = u
	}

	a, err := assignPayout(tx, payoutRequest{UserID: session.UserID, ExpectedTotal: req.ExpectedTotalCents,
		RequestedBy: "shopper", Destination: dest, IdemKey: req.IdempotencyKey})
	switch {
	case errors.Is(err, errNoVenmo):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Where should we send it? Add your Venmo username.", "code": "venmo_required"})
		return
	case errors.Is(err, errDestinationChanged):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Your Venmo username changed. Check it and try again."})
		return
	case errors.Is(err, errPayoutMismatch):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Your balance changed. Check it and try again."})
		return
	case errors.Is(err, errNothingToPay):
		// Nothing new is due. A payout already on its way answers the repeat.
		open := payoutAssignment{Status: payoutSending}
		qerr := tx.QueryRow(`SELECT id, amount_cents, venmo_username FROM payouts
			WHERE user_id = ? AND status = 'sending' ORDER BY id DESC LIMIT 1`, session.UserID).
			Scan(&open.PayoutID, &open.TotalCents, &open.VenmoUsername)
		if qerr != nil && qerr != sql.ErrNoRows {
			dbError(w, qerr, "Cash out failed")
			return
		}
		if err := tx.Commit(); err != nil { // keeps a username the shopper just typed
			dbError(w, err, "Cash out failed")
			return
		}
		if qerr == sql.ErrNoRows {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Nothing to cash out right now."})
			return
		}
		writeCashOut(w, open)
		return
	case err != nil:
		if isUniqueViolation(err) { // the same key raced in; the other request owns it
			writeJSON(w, http.StatusConflict, map[string]string{"error": "This cash out is already on its way. Reload to see it."})
			return
		}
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
		"status":         a.Status,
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

// handleAdminPayoutAction routes the admin's payout steps:
//
//	GET  /api/admin/payouts/open          'sending' payouts, the Venmo username, and who is sending each
//	POST /api/admin/payouts/start         start a payout for a user (assignPayout)
//	POST /api/admin/payouts/{id}/claim    "I am sending this": one admin at a time
//	POST /api/admin/payouts/{id}/sent     {transfer_ref}: the payout and its rebates are paid
//	POST /api/admin/payouts/{id}/failed   {reason}: the money returns to the shopper's balance
//
// Sent needs the caller's claim (or an expired one). Failed is refused while
// another admin's claim is active: they may be sending it right now. Each
// transition happens once; repeats are answered without a second change.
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
		s.listOpenPayouts(w, admin.UserID)
		return
	}
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	var id int64
	action := rest
	if rest != "start" {
		parts := strings.Split(rest, "/")
		if len(parts) != 2 || (parts[1] != "claim" && parts[1] != "sent" && parts[1] != "failed") {
			writeNotFound(w, "Not found")
			return
		}
		var err error
		id, err = strconv.ParseInt(parts[0], 10, 64)
		if err != nil || id <= 0 {
			writeBadRequest(w, "Invalid payout id")
			return
		}
		action = parts[1]
	}
	if checkRateLimitBucket(&adminPayoutLimiter, adminPayoutKey{s, admin.UserID}, adminPayoutWindow, adminPayoutMax) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many payout requests. Try again later."})
		return
	}
	switch action {
	case "start":
		s.startAdminPayout(w, r, admin.UserID)
	case "claim":
		s.claimPayout(w, admin.UserID, id)
	default:
		var req struct {
			TransferRef string `json:"transfer_ref"`
			Reason      string `json:"reason"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if action == "sent" {
			s.markPayoutSent(w, admin.UserID, id, strings.TrimSpace(req.TransferRef))
		} else {
			s.markPayoutFailed(w, admin.UserID, id, strings.TrimSpace(req.Reason))
		}
	}
}

// startAdminPayout handles POST /api/admin/payouts/start {user_id,
// venmo_username, rebate_ids?, expected_total_cents?}: it puts the user's
// payable rebates in a new 'sending' payout to venmo_username (the one the
// admin saw, which must still be the saved one). With rebate_ids it takes
// exactly those (all must be the user's and payable, and their sum must equal
// expected_total_cents when given), else 409; without them it takes every
// payable rebate of the user. Each issued row records issued_at and issued_by.
func (s *Server) startAdminPayout(w http.ResponseWriter, r *http.Request, adminID string) {
	var req struct {
		UserID             string  `json:"user_id"`
		VenmoUsername      string  `json:"venmo_username"`
		RebateIDs          []int64 `json:"rebate_ids"`
		ExpectedTotalCents *int64  `json:"expected_total_cents"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.UserID == "" {
		writeBadRequest(w, "user_id is required")
		return
	}
	if len(req.RebateIDs) > maxPayoutRebateIDs {
		writeBadRequest(w, fmt.Sprintf("rebate_ids holds at most %d ids", maxPayoutRebateIDs))
		return
	}
	seen := make(map[int64]bool, len(req.RebateIDs))
	for _, id := range req.RebateIDs {
		if id <= 0 || seen[id] {
			writeBadRequest(w, "rebate_ids must be distinct positive ids")
			return
		}
		seen[id] = true
	}
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to update payouts")
		return
	}
	defer tx.Rollback()

	a, err := assignPayout(tx, payoutRequest{UserID: req.UserID, RebateIDs: req.RebateIDs,
		ExpectedTotal: req.ExpectedTotalCents, RequestedBy: adminID, Destination: req.VenmoUsername})
	switch {
	case errors.Is(err, errNoVenmo):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "This shopper has no Venmo username yet. They add it at their first Cash out."})
		return
	case errors.Is(err, errDestinationChanged):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "The shopper's Venmo username changed. Reload and try again."})
		return
	case errors.Is(err, errNothingToPay) && len(req.RebateIDs) == 0 && (req.ExpectedTotalCents == nil || *req.ExpectedTotalCents == 0):
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "updated": 0, "total_cents": 0})
		return
	case errors.Is(err, errNothingToPay), errors.Is(err, errPayoutMismatch):
		writeJSON(w, http.StatusConflict, map[string]string{"error": errPayoutChanged})
		return
	case err != nil:
		dbError(w, err, "Failed to update payouts")
		return
	}
	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to update payouts")
		return
	}
	log.Printf("[admin-payouts] admin %s started payout %d: %d rebates (%d cents) for user %s", adminID, a.PayoutID, a.RebateCount, a.TotalCents, req.UserID)
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "updated": a.RebateCount, "total_cents": a.TotalCents,
		"payout_id": a.PayoutID, "venmo_username": a.VenmoUsername})
}

func (s *Server) listOpenPayouts(w http.ResponseWriter, adminID string) {
	rows, err := s.db.Query(`SELECT p.id, p.user_id, COALESCE(u.name,''), COALESCE(u.email,''), p.amount_cents,
		       p.venmo_username, p.created_at,
		       (SELECT COUNT(*) FROM swap_rebates sr WHERE sr.payout_id = p.id),
		       p.sending_by, ` + claimActiveSQL + `
		FROM payouts p JOIN users u ON u.id = p.user_id
		WHERE p.status = 'sending' ORDER BY p.id`)
	if err != nil {
		dbError(w, err, "Failed to load payouts")
		return
	}
	defer rows.Close()
	type openPayout struct {
		ID             int64  `json:"id"`
		UserID         string `json:"user_id"`
		Name           string `json:"name"`
		Email          string `json:"email"`
		AmountCents    int64  `json:"amount_cents"`
		VenmoUsername  string `json:"venmo_username"`
		CreatedAt      string `json:"created_at"`
		RebateCount    int    `json:"rebate_count"`
		ClaimedByMe    bool   `json:"claimed_by_me"`    // I claimed it (active or expired)
		ClaimedByOther bool   `json:"claimed_by_other"` // another admin's claim is active
	}
	out := []openPayout{}
	for rows.Next() {
		var p openPayout
		var sendingBy string
		var active bool
		if err := rows.Scan(&p.ID, &p.UserID, &p.Name, &p.Email, &p.AmountCents, &p.VenmoUsername, &p.CreatedAt, &p.RebateCount, &sendingBy, &active); err != nil {
			log.Printf("[payouts] scan error: %v", err)
			continue
		}
		p.ClaimedByMe = sendingBy == adminID
		p.ClaimedByOther = sendingBy != "" && sendingBy != adminID && active
		out = append(out, p)
	}
	writeJSON(w, http.StatusOK, out)
}

// payoutRow is a payout's state, read and locked inside tx.
type payoutRow struct {
	Status      string
	TransferRef string
	SendingBy   string
	ClaimActive bool
}

// loadPayoutRow reads and locks a payout. found is false when there is none.
func loadPayoutRow(tx *PGTx, id int64) (p payoutRow, found bool, err error) {
	err = tx.QueryRow("SELECT p.status, p.transfer_ref, p.sending_by, "+claimActiveSQL+" FROM payouts p WHERE p.id = ? FOR UPDATE", id).
		Scan(&p.Status, &p.TransferRef, &p.SendingBy, &p.ClaimActive)
	if err == sql.ErrNoRows {
		return p, false, nil
	}
	return p, err == nil, err
}

// claimPayout records that adminID is sending payout id now. It wins when
// nobody holds an active claim (or adminID already does), atomically.
func (s *Server) claimPayout(w http.ResponseWriter, adminID string, id int64) {
	res, err := s.db.Exec(`UPDATE payouts p SET sending_by = ?, claimed_at = NOW()
		WHERE p.id = ? AND p.status = 'sending' AND (p.sending_by = ? OR NOT `+claimActiveSQL+`)`, adminID, id, adminID)
	if err != nil {
		dbError(w, err, "Failed to claim payout")
		return
	}
	if n, _ := res.RowsAffected(); n == 1 {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "claimed_by_me": true})
		return
	}
	var status string
	if err := s.db.QueryRow("SELECT status FROM payouts WHERE id = ?", id).Scan(&status); err == sql.ErrNoRows {
		writeNotFound(w, "Payout not found")
		return
	} else if err != nil {
		dbError(w, err, "Failed to claim payout")
		return
	}
	if status != payoutSending {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "This payout is already " + status + "."})
		return
	}
	writeJSON(w, http.StatusConflict, map[string]string{"error": "Another admin is sending this payout."})
}

func (s *Server) markPayoutSent(w http.ResponseWriter, adminID string, id int64, ref string) {
	if !transferRefRe.MatchString(ref) {
		writeBadRequest(w, "Enter the Venmo transaction id: 16 to 30 digits.")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	defer tx.Rollback()
	p, found, err := loadPayoutRow(tx, id)
	if err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	if !found {
		writeNotFound(w, "Payout not found")
		return
	}
	if p.Status == payoutPaid && p.TransferRef == ref {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "status": payoutPaid})
		return
	}
	if p.Status != payoutSending {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "This payout is already " + p.Status + "."})
		return
	}
	if p.SendingBy == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Claim this payout before you send it."})
		return
	}
	if p.SendingBy != adminID && p.ClaimActive {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Another admin is sending this payout."})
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
		if isUniqueViolation(err) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "That transfer id is already recorded on another payout."})
			return
		}
		dbError(w, err, "Failed to update payout")
		return
	}
	log.Printf("[payouts] admin %s marked payout %d sent (%d rebates)", adminID, id, n)
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "status": payoutPaid, "updated": n})
}

func (s *Server) markPayoutFailed(w http.ResponseWriter, adminID string, id int64, reason string) {
	if !payoutFailureReasons[reason] {
		writeBadRequest(w, "reason must be one of username_not_found, payment_declined, returned, other")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	defer tx.Rollback()
	p, found, err := loadPayoutRow(tx, id)
	if err != nil {
		dbError(w, err, "Failed to update payout")
		return
	}
	if !found {
		writeNotFound(w, "Payout not found")
		return
	}
	if p.Status == payoutFailed {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "status": payoutFailed})
		return
	}
	if p.Status != payoutSending {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "This payout is already " + p.Status + "."})
		return
	}
	if p.SendingBy != "" && p.SendingBy != adminID && p.ClaimActive {
		// They may be sending it right now: releasing the money could pay twice.
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Another admin is sending this payout. Check Venmo with them first."})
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
	log.Printf("[payouts] admin %s marked payout %d failed (%s); %d rebates back to available", adminID, id, reason, n)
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
