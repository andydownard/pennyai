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
	"time"
)

// The admin's side of payouts. There is no Venmo API, so one admin at a time
// owns a payout while sending it:
//
//  1. Start payout puts a user's due rebates in a 'sending' payout.
//  2. Claim ("I'm sending this") makes the caller its only sender and
//     freezes the recipient: a later username change never touches it.
//  3. The admin sends the money in Venmo, then records the Venmo transaction
//     id (Mark sent) or that it failed (Mark failed). Both need the caller's
//     own active claim.
//
// A claim expires after payoutClaimTTL. An expired claim of another admin is
// taken over only after the new admin confirms, with a listed reason, that
// the money was not sent, so an unrecorded transfer is never sent twice.

// payoutClaimTTL is how long an admin's claim on a payout lasts.
const payoutClaimTTL = 30 * time.Minute

// claimActiveSQL is true for a payouts row (alias p) whose claim has not
// expired.
var claimActiveSQL = fmt.Sprintf("(p.sending_by <> '' AND p.claimed_at > NOW() - INTERVAL '%d minutes')", int(payoutClaimTTL/time.Minute))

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

// payoutTakeoverReasons: how the admin taking over an expired claim knows
// the money was not sent.
var payoutTakeoverReasons = map[string]bool{
	"venmo_checked_not_sent":     true,
	"claimer_confirmed_not_sent": true,
}

// handleAdminPayoutAction routes the admin's payout steps:
//
//	GET  /api/admin/payouts/open          'sending' payouts and their claims
//	GET  /api/admin/payouts/legacy        rows to reconcile before shopper cash out opens
//	POST /api/admin/payouts/start         start a payout for a user (assignPayout)
//	POST /api/admin/payouts/{id}/claim    "I'm sending this" {takeover_reason?}
//	POST /api/admin/payouts/{id}/sent     {transfer_ref}: the payout and its rebates are paid
//	POST /api/admin/payouts/{id}/failed   {reason}: the money returns to the shopper's balance
//
// Each transition happens once; repeats are answered without a second change.
func (s *Server) handleAdminPayoutAction(w http.ResponseWriter, r *http.Request) {
	admin, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/admin/payouts/")
	if rest == "open" || rest == "legacy" {
		if !requireMethod(w, r, http.MethodGet) {
			return
		}
		if rest == "open" {
			s.listOpenPayouts(w, admin.UserID)
		} else {
			s.listLegacyRebates(w)
		}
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
	if !s.moneyGuardsOK(w) { // the ledger's storage guards (brand_ledger.go)
		return
	}
	if checkRateLimitBucket(&adminPayoutLimiter, adminPayoutKey{s, admin.UserID}, adminPayoutWindow, adminPayoutMax) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many payout requests. Try again later."})
		return
	}
	if action == "start" {
		s.startAdminPayout(w, r, admin.UserID)
		return
	}
	var req struct {
		TransferRef    string `json:"transfer_ref"`
		Reason         string `json:"reason"`
		TakeoverReason string `json:"takeover_reason"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	switch action {
	case "claim":
		s.claimPayout(w, admin.UserID, id, strings.TrimSpace(req.TakeoverReason))
	case "sent":
		s.markPayoutSent(w, admin.UserID, id, strings.TrimSpace(req.TransferRef))
	default:
		s.markPayoutFailed(w, admin.UserID, id, strings.TrimSpace(req.Reason))
	}
}

// startAdminPayout handles POST /api/admin/payouts/start {user_id,
// venmo_username, idempotency_key, rebate_ids?, expected_total_cents?}: it
// puts the user's payable rebates in a new 'sending' payout to
// venmo_username (the one the admin saw, which must still be the saved one).
// With rebate_ids it takes exactly those (all must be the user's and
// payable, and their sum must equal expected_total_cents when given), else
// 409; without them it takes every payable rebate of the user. A repeat with
// the same idempotency_key answers with the payout that attempt started.
func (s *Server) startAdminPayout(w http.ResponseWriter, r *http.Request, adminID string) {
	var req struct {
		UserID             string  `json:"user_id"`
		VenmoUsername      string  `json:"venmo_username"`
		IdempotencyKey     string  `json:"idempotency_key"`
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
	if !idemKeyRe.MatchString(req.IdempotencyKey) {
		writeBadRequest(w, "idempotency_key is required (8 to 64 letters, digits or -)")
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

	if prior, found, err := findAttempt(tx, adminID, req.IdempotencyKey); err != nil {
		dbError(w, err, "Failed to update payouts")
		return
	} else if found {
		writeStarted(w, prior)
		return
	}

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
	if err := recordAttempt(tx, adminID, req.IdempotencyKey, a.PayoutID); err != nil {
		dbError(w, err, "Failed to update payouts")
		return
	}
	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to update payouts")
		return
	}
	log.Printf("[admin-payouts] admin %s started payout %d: %d rebates (%d cents) for user %s", adminID, a.PayoutID, a.RebateCount, a.TotalCents, req.UserID)
	writeStarted(w, a)
}

func writeStarted(w http.ResponseWriter, a payoutAssignment) {
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "updated": a.RebateCount, "total_cents": a.TotalCents,
		"payout_id": a.PayoutID, "venmo_username": a.VenmoUsername, "status": a.Status})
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
		ID            int64  `json:"id"`
		UserID        string `json:"user_id"`
		Name          string `json:"name"`
		Email         string `json:"email"`
		AmountCents   int64  `json:"amount_cents"`
		VenmoUsername string `json:"venmo_username"`
		CreatedAt     string `json:"created_at"`
		RebateCount   int    `json:"rebate_count"`
		// Claim is "", "mine" (active), "mine_expired", "other" (active) or
		// "other_expired" (take over only after confirming it was not sent).
		Claim string `json:"claim"`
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
		p.Claim = claimState(sendingBy, adminID, active)
		out = append(out, p)
	}
	writeJSON(w, http.StatusOK, out)
}

func claimState(sendingBy, adminID string, active bool) string {
	switch {
	case sendingBy == "":
		return ""
	case sendingBy == adminID && active:
		return "mine"
	case sendingBy == adminID:
		return "mine_expired"
	case active:
		return "other"
	default:
		return "other_expired"
	}
}

// listLegacyRebates handles GET /api/admin/payouts/legacy: the rows Andy
// reconciles before setting SHOPPER_CASHOUT_ENABLED=1 (DEPLOYMENT.md):
// 'issued' rows marked by the old Mark Paid (no payout; were they really
// paid?), grandfathered 'verified' rows (no ledger check; is there proof of
// purchase?), and grandfathered 'pending' / 'pending_purchase' rows of
// brand-money deals (they skip the funding check once proven; did the brand
// fund them?).
func (s *Server) listLegacyRebates(w http.ResponseWriter) {
	rows, err := s.db.Query(`SELECT sr.id, sr.user_id, COALESCE(u.name,''), COALESCE(u.venmo_username,''), sr.amount_cents,
		       sr.status, sr.created_at, sr.issued_at, sr.issued_by, sr.verified_at, bd.offer_brand, bd.offer_product
		FROM swap_rebates sr JOIN users u ON u.id = sr.user_id JOIN brand_deals bd ON bd.id = sr.deal_id
		WHERE (sr.status = 'issued' AND sr.payout_id IS NULL)
		   OR (sr.status = 'verified' AND NOT sr.ledger_required)
		   OR (sr.status IN ('pending', 'pending_purchase') AND ` + grandfatheredRebateSQL + ` AND ` + brandMoneyDealSQL + `)
		ORDER BY sr.status, sr.id`)
	if err != nil {
		dbError(w, err, "Failed to load legacy rebates")
		return
	}
	defer rows.Close()
	type legacyRow struct {
		ID            int64  `json:"id"`
		UserID        string `json:"user_id"`
		Name          string `json:"name"`
		VenmoUsername string `json:"venmo_username"`
		AmountCents   int64  `json:"amount_cents"`
		Status        string `json:"status"`
		CreatedAt     string `json:"created_at"`
		IssuedAt      string `json:"issued_at"`
		IssuedBy      string `json:"issued_by"`
		VerifiedAt    string `json:"verified_at"`
		Deal          string `json:"deal"`
	}
	out := map[string][]legacyRow{"issued": {}, "verified": {}, "pending": {}, "pending_purchase": {}}
	for rows.Next() {
		var l legacyRow
		var issuedAt, verifiedAt sql.NullString
		var brand, product string
		if err := rows.Scan(&l.ID, &l.UserID, &l.Name, &l.VenmoUsername, &l.AmountCents, &l.Status, &l.CreatedAt,
			&issuedAt, &l.IssuedBy, &verifiedAt, &brand, &product); err != nil {
			log.Printf("[payouts] legacy scan error: %v", err)
			continue
		}
		l.IssuedAt, l.VerifiedAt, l.Deal = issuedAt.String, verifiedAt.String, strings.TrimSpace(brand+" "+product)
		out[l.Status] = append(out[l.Status], l)
	}
	writeJSON(w, http.StatusOK, out)
}

// payoutRow is a payout's state, read and locked inside tx.
type payoutRow struct {
	Status        string
	TransferRef   string
	SendingBy     string
	ClaimActive   bool
	VenmoUsername string
	AmountCents   int64
}

// loadPayoutRow reads and locks a payout. found is false when there is none.
func loadPayoutRow(tx *PGTx, id int64) (p payoutRow, found bool, err error) {
	err = tx.QueryRow("SELECT p.status, p.transfer_ref, p.sending_by, "+claimActiveSQL+", p.venmo_username, p.amount_cents FROM payouts p WHERE p.id = ? FOR UPDATE", id).
		Scan(&p.Status, &p.TransferRef, &p.SendingBy, &p.ClaimActive, &p.VenmoUsername, &p.AmountCents)
	if err == sql.ErrNoRows {
		return p, false, nil
	}
	return p, err == nil, err
}

// beginPayout opens a transaction and locks payout id. It writes the answer
// and returns ok=false when the payout is missing or the read failed.
func (s *Server) beginPayout(w http.ResponseWriter, id int64, msg string) (*PGTx, payoutRow, bool) {
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, msg)
		return nil, payoutRow{}, false
	}
	p, found, err := loadPayoutRow(tx, id)
	if err != nil {
		tx.Rollback()
		dbError(w, err, msg)
		return nil, p, false
	}
	if !found {
		tx.Rollback()
		writeNotFound(w, "Payout not found")
		return nil, p, false
	}
	return tx, p, true
}

// claimPayout makes adminID the only sender of payout id and answers with
// the recipient, which is frozen from now on. A claim of another admin that
// is still active is refused; an expired one is taken over only with a
// takeoverReason confirming the money was not sent.
func (s *Server) claimPayout(w http.ResponseWriter, adminID string, id int64, takeoverReason string) {
	tx, p, ok := s.beginPayout(w, id, "Failed to claim payout")
	if !ok {
		return
	}
	defer tx.Rollback()
	if p.Status != payoutSending {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "This payout is already " + p.Status + "."})
		return
	}
	takenFrom := ""
	if p.SendingBy != "" && p.SendingBy != adminID {
		if p.ClaimActive {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Another admin is sending this payout."})
			return
		}
		if !payoutTakeoverReasons[takeoverReason] {
			writeJSON(w, http.StatusConflict, map[string]string{"code": "takeover_needs_reason",
				"error": "Another admin's claim expired. Check Venmo first, then confirm it was not sent."})
			return
		}
		takenFrom = p.SendingBy
	}
	if _, err := tx.Exec(`UPDATE payouts SET sending_by = ?, claimed_at = NOW(),
		taken_over_from = CASE WHEN ? <> '' THEN ? ELSE taken_over_from END,
		takeover_reason = CASE WHEN ? <> '' THEN ? ELSE takeover_reason END
		WHERE id = ? AND status = 'sending'`, adminID, takenFrom, takenFrom, takenFrom, takeoverReason, id); err != nil {
		dbError(w, err, "Failed to claim payout")
		return
	}
	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to claim payout")
		return
	}
	if takenFrom != "" {
		log.Printf("[payouts] admin %s took over payout %d from %s (%s)", adminID, id, takenFrom, takeoverReason)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "claim": "mine",
		"venmo_username": p.VenmoUsername, "amount_cents": p.AmountCents})
}

// requireOwnClaim answers 409 unless adminID holds an active claim on p.
func requireOwnClaim(w http.ResponseWriter, p payoutRow, adminID string) bool {
	switch {
	case p.SendingBy == adminID && p.ClaimActive:
		return true
	case p.SendingBy != "" && p.SendingBy != adminID && p.ClaimActive:
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Another admin is sending this payout."})
	default:
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Claim this payout before you record anything."})
	}
	return false
}

func (s *Server) markPayoutSent(w http.ResponseWriter, adminID string, id int64, ref string) {
	if !transferRefRe.MatchString(ref) {
		writeBadRequest(w, "Enter the Venmo transaction id: 16 to 30 digits.")
		return
	}
	tx, p, ok := s.beginPayout(w, id, "Failed to update payout")
	if !ok {
		return
	}
	defer tx.Rollback()
	if p.Status == payoutPaid && p.TransferRef == ref {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "status": payoutPaid})
		return
	}
	if p.Status != payoutSending {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "This payout is already " + p.Status + "."})
		return
	}
	if !requireOwnClaim(w, p, adminID) {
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
	tx, p, ok := s.beginPayout(w, id, "Failed to update payout")
	if !ok {
		return
	}
	defer tx.Rollback()
	if p.Status == payoutFailed {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "status": payoutFailed})
		return
	}
	if p.Status != payoutSending {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "This payout is already " + p.Status + "."})
		return
	}
	if !requireOwnClaim(w, p, adminID) {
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
