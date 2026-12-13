package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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
// until the admin who holds its claim (payouts_admin.go) records the Venmo
// transaction id ('paid', and only then are its rebates 'paid') or records
// that the transfer failed ('failed', and its rebates return to their
// earlier payable status, once). There is no Venmo API: the admin sends the
// money in Venmo and records the result here.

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
	// errDestinationChanged: the saved username is not the one the caller
	// confirmed (a stale page).
	errDestinationChanged = errors.New("Venmo username changed")
)

// isUniqueViolation reports a PostgreSQL unique_violation (23505).
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// payoutAssignment is what assignPayout did, or the payout an attempt found.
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
}

// Venmo usernames are 5 to 30 letters, digits, hyphens or underscores, with
// at least one letter. Groflo never stores phone numbers: after dropping the
// separators, a run of 7 or more digits anywhere in the value is treated as
// a phone number and refused. An "ext"/"x" extension needs no special case:
// the number before it already is such a run ("202-555-0142x9").
var (
	venmoUsernameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{5,30}$`)
	phoneDigitsRe   = regexp.MustCompile(`[0-9]{7,}`)
	hasLetterRe     = regexp.MustCompile(`[A-Za-z]`)
)

// looksLikePhone reports a phone number anywhere in s.
func looksLikePhone(s string) bool {
	s = strings.NewReplacer("-", "", "_", "", ".", "", " ", "", "(", "", ")", "", "+", "").Replace(s)
	return phoneDigitsRe.MatchString(s)
}

// normalizeVenmoUsername trims spaces and one leading '@' and checks the
// format. It returns the username without '@'.
func normalizeVenmoUsername(raw string) (string, error) {
	u := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if !venmoUsernameRe.MatchString(u) || !hasLetterRe.MatchString(u) || looksLikePhone(u) {
		return "", errors.New("Enter your Venmo username: 5 to 30 letters, numbers, - or _. Not a phone number.")
	}
	return u, nil
}

// idemKeyRe is a client's attempt key. Only its SHA-256 digest is stored.
var idemKeyRe = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

func keyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// findAttempt locks attempt (actor, key) for the rest of tx, then returns
// the payout an earlier successful attempt with it got, in its current
// state. found is false when there was none. The lock (a transaction-scoped
// advisory lock on the actor and key digest) makes a concurrent repeat wait,
// then find this attempt's payout instead of starting another.
func findAttempt(tx *PGTx, actor, key string) (a payoutAssignment, found bool, err error) {
	if _, err = tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "payout_attempt:"+actor+":"+keyDigest(key)); err != nil {
		return a, false, err
	}
	err = tx.QueryRow(`SELECT p.id, p.amount_cents, p.venmo_username, p.status,
		(SELECT COUNT(*) FROM swap_rebates sr WHERE sr.payout_id = p.id)
		FROM payout_attempts pa JOIN payouts p ON p.id = pa.payout_id
		WHERE pa.actor = ? AND pa.key_digest = ?`, actor, keyDigest(key)).
		Scan(&a.PayoutID, &a.TotalCents, &a.VenmoUsername, &a.Status, &a.RebateCount)
	if err == sql.ErrNoRows {
		return a, false, nil
	}
	return a, err == nil, err
}

// errAttemptTaken: attempt (actor, key) already holds another payout. The
// lock taken by findAttempt prevents it; seeing it means a bug, so the
// caller rolls back.
var errAttemptTaken = errors.New("payout attempt already recorded")

// recordAttempt remembers that attempt (actor, key) got payoutID, through
// every later state of the payout. A repeat of the same attempt finds it.
// Call it only after findAttempt in the same transaction.
func recordAttempt(tx *PGTx, actor, key string, payoutID int64) error {
	res, err := tx.Exec(`INSERT INTO payout_attempts (actor, key_digest, payout_id) VALUES (?, ?, ?)
		ON CONFLICT (actor, key_digest) DO NOTHING`, actor, keyDigest(key), payoutID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errAttemptTaken
	}
	return nil
}

// lockUserVenmo locks the user's row for the rest of tx and returns the
// saved Venmo username. Cash out and assignPayout both take it before any
// payout or rebate row, so a username change and a payout start never
// interleave: the payout always goes to the username saved when it starts.
func lockUserVenmo(tx *PGTx, userID string) (string, error) {
	var u string
	err := tx.QueryRow("SELECT COALESCE(venmo_username,'') FROM users WHERE id = ? FOR UPDATE", userID).Scan(&u)
	if err == sql.ErrNoRows { // no such user: no username and, below, nothing to pay
		return "", nil
	}
	return u, err
}

// assignPayout, inside tx, assigns the user's verified, due rebates to a new
// 'sending' payout to req.Destination, which must be the user's saved Venmo
// username. With RebateIDs it assigns exactly those (all must be the user's
// and due), else every due rebate. ExpectedTotal, when given, must equal the
// sum. The rows are locked FOR UPDATE and flipped with a conditional UPDATE,
// so a concurrent call waits, then finds them taken: no rebate is ever in two
// payouts.
func assignPayout(tx *PGTx, req payoutRequest) (payoutAssignment, error) {
	out := payoutAssignment{Status: payoutSending}
	saved, err := lockUserVenmo(tx, req.UserID)
	if err != nil {
		return out, err
	}
	sel := "SELECT sr.id, sr.amount_cents FROM swap_rebates sr WHERE sr.user_id = ? AND " + payableRebateSQL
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
	// The user row is locked, so this is the username saved when the money
	// leaves the balance.
	out.VenmoUsername = saved
	if out.VenmoUsername == "" {
		return out, errNoVenmo
	}
	if strings.TrimPrefix(strings.TrimSpace(req.Destination), "@") != out.VenmoUsername {
		return out, errDestinationChanged
	}

	if err := tx.QueryRow(`INSERT INTO payouts (user_id, amount_cents, venmo_username, status, requested_by)
		VALUES (?, ?, ?, 'sending', ?) RETURNING id`, req.UserID, out.TotalCents, out.VenmoUsername, req.RequestedBy).Scan(&out.PayoutID); err != nil {
		return out, err
	}
	// issued_by keeps the admin audit trail (REB-8); a shopper's own cash out
	// leaves it empty.
	issuedBy := ""
	if req.RequestedBy != "shopper" {
		issuedBy = req.RequestedBy
	}
	upd := "UPDATE swap_rebates sr SET status = 'issued', pre_payout_status = sr.status, payout_id = ?, issued_at = NOW(), issued_by = ? " +
		"WHERE sr.user_id = ? AND " + payableRebateSQL + " AND sr.id IN (" + placeholders(len(ids)) + ")"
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

// handleCashOut handles POST /api/earnings/cashout. It answers 403 (code
// cashout_closed) until SHOPPER_CASHOUT_ENABLED=1. Body:
//   - idempotency_key (required): one per Cash out attempt. A repeat with the
//     same key returns that attempt's payout in whatever state it is now
//     (even 'failed'), and never starts another.
//   - venmo_username: the username typed in "Where should we send it?". It
//     is saved (and redirects a sending payout no admin has claimed yet) and
//     is the destination.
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
	if !s.config.ShopperCashoutEnabled {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cash out opens soon.", "code": "cashout_closed"})
		return
	}
	if !s.moneyGuardsOK(w) { // the ledger's storage guards (brand_ledger.go)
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

	// The user row first: a concurrent admin start waits here, so it can
	// never freeze a username this request is about to change.
	if _, err := lockUserVenmo(tx, session.UserID); err != nil {
		dbError(w, err, "Cash out failed")
		return
	}
	// The same attempt again: answer with its payout, whatever happened to it.
	if prior, found, err := findAttempt(tx, session.UserID, req.IdempotencyKey); err != nil {
		dbError(w, err, "Cash out failed")
		return
	} else if found {
		writeCashOut(w, prior)
		return
	}

	dest := req.ConfirmVenmoUsername
	if req.VenmoUsername != nil {
		u, err := normalizeVenmoUsername(*req.VenmoUsername)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error(), "code": "venmo_invalid"})
			return
		}
		if err := saveVenmoUsername(tx, session.UserID, u); err != nil {
			dbError(w, err, "Cash out failed")
			return
		}
		dest = u
	}

	a, err := assignPayout(tx, payoutRequest{UserID: session.UserID, ExpectedTotal: req.ExpectedTotalCents,
		RequestedBy: "shopper", Destination: dest})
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
		// Nothing new is due. A payout already on its way answers the repeat,
		// and this attempt is remembered against it.
		open := payoutAssignment{Status: payoutSending}
		qerr := tx.QueryRow(`SELECT id, amount_cents, venmo_username FROM payouts
			WHERE user_id = ? AND status = 'sending' ORDER BY id DESC LIMIT 1`, session.UserID).
			Scan(&open.PayoutID, &open.TotalCents, &open.VenmoUsername)
		if qerr != nil && qerr != sql.ErrNoRows {
			dbError(w, qerr, "Cash out failed")
			return
		}
		if qerr == nil {
			if err := recordAttempt(tx, session.UserID, req.IdempotencyKey, open.PayoutID); err != nil {
				dbError(w, err, "Cash out failed")
				return
			}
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
		dbError(w, err, "Cash out failed")
		return
	}
	if err := recordAttempt(tx, session.UserID, req.IdempotencyKey, a.PayoutID); err != nil {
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

// saveVenmoUsername saves the user's Venmo username u (already normalized)
// inside tx, which holds the user row lock. It also redirects a sending
// payout no admin has claimed yet; a claimed payout keeps the recipient its
// admin was shown.
func saveVenmoUsername(tx *PGTx, userID, u string) error {
	if _, err := tx.Exec("UPDATE users SET venmo_username = ? WHERE id = ?", u, userID); err != nil {
		return err
	}
	_, err := tx.Exec("UPDATE payouts SET venmo_username = ? WHERE user_id = ? AND status = 'sending' AND sending_by = ''", u, userID)
	return err
}

// venmoSaveLimiter caps a shopper's username changes.
var venmoSaveLimiter sync.Map

// handleSaveVenmo handles PUT /api/earnings/venmo {venmo_username}: the
// Balance page's "Change". It works while Cash out is closed too.
func (s *Server) handleSaveVenmo(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPut) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if checkRateLimitBucket(&venmoSaveLimiter, cashOutKey{s, session.UserID}, cashOutWindow, cashOutMax) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many tries. Try again later."})
		return
	}
	var req struct {
		VenmoUsername string `json:"venmo_username"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	u, err := normalizeVenmoUsername(req.VenmoUsername)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error(), "code": "venmo_invalid"})
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to save")
		return
	}
	defer tx.Rollback()
	if _, err := lockUserVenmo(tx, session.UserID); err != nil {
		dbError(w, err, "Failed to save")
		return
	}
	if err := saveVenmoUsername(tx, session.UserID, u); err != nil {
		dbError(w, err, "Failed to save")
		return
	}
	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to save")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "venmo_username": u})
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

// payoutSummary is the shopper's latest payout and the one Penny celebrates.
type payoutSummary struct {
	PayoutID      int64  `json:"payout_id"`
	Status        string `json:"status"`
	AmountCents   int64  `json:"amount_cents"`
	VenmoUsername string `json:"venmo_username"`
	CreatedAt     string `json:"created_at"`
	SettledAt     string `json:"settled_at"`
}

// loadFailedPayouts returns the user's failed payouts not yet addressed: the
// ones sent to the username still saved. Changing the username addresses
// them. The Balance page shows each one.
func loadFailedPayouts(db *PGDB, userID string) []payoutSummary {
	out := []payoutSummary{}
	rows, err := db.Query(`SELECT p.id, p.status, p.amount_cents, p.venmo_username, p.created_at, p.settled_at
		FROM payouts p JOIN users u ON u.id = p.user_id
		WHERE p.user_id = ? AND p.status = 'failed' AND p.venmo_username = u.venmo_username ORDER BY p.id`, userID)
	if err != nil {
		log.Printf("[payouts] failed list: %v", err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var p payoutSummary
		var settled sql.NullString
		if err := rows.Scan(&p.PayoutID, &p.Status, &p.AmountCents, &p.VenmoUsername, &p.CreatedAt, &settled); err != nil {
			log.Printf("[payouts] failed list scan: %v", err)
			continue
		}
		p.SettledAt = settled.String
		out = append(out, p)
	}
	return out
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
