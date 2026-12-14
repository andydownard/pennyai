package main

import (
	"database/sql"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// handleEarnings routes GET /api/earnings, POST /api/earnings/cashout,
// PUT /api/earnings/venmo, POST /api/earnings/payouts/{id}/seen and
// POST /api/earnings/{id}/upload.
func (s *Server) handleEarnings(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/earnings/cashout" {
		s.handleCashOut(w, r)
		return
	}
	if r.URL.Path == "/api/earnings/venmo" {
		s.handleSaveVenmo(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/earnings/payouts/") && strings.HasSuffix(r.URL.Path, "/seen") {
		s.handlePayoutSeen(w, r)
		return
	}
	// Route: /api/earnings/{id}/upload
	if strings.HasPrefix(r.URL.Path, "/api/earnings/") && strings.HasSuffix(r.URL.Path, "/upload") {
		s.handleEarningsUpload(w, r)
		return
	}

	// Route: GET /api/earnings
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	// Optional ?days=7|30|90 filter
	var daysFilter int
	if d := r.URL.Query().Get("days"); d != "" {
		if parsed, err := strconv.Atoi(d); err == nil && (parsed == 7 || parsed == 30 || parsed == 90) {
			daysFilter = parsed
		}
	}

	// The swapped item's name shows only when the item is on the caller's
	// household list: swap_events.item_id was once client-chosen, so an old
	// row can point at another household's item.
	householdClause, householdArgs := householdItemsWhereClause(s.db, session.UserID)
	// Every row is read: the balances (Available, Coming, Sending, Paid) are
	// over all of the shopper's rebates, the same set Cash out assigns from.
	// ?days= and the 200-row cap limit only the listed activity (and the
	// older total/pending/paid fields, which follow the list as before).
	inWindow := "TRUE"
	windowArgs := []interface{}{}
	if daysFilter > 0 {
		inWindow = "(sr.created_at >= datetime('now', ?))"
		windowArgs = append(windowArgs, fmt.Sprintf("-%d days", daysFilter))
	}
	query := `
		SELECT sr.id, bd.offer_brand, bd.offer_product, bd.competitor_product,
		       COALESCE(li.name, ''), sr.amount_cents, sr.status, sr.created_at,
		       sr.attachment_path, sr.verified_amount_cents, COALESCE(sr.verified_at, ''),
		       bd.deal_type,
		       ` + payableRebateSQL + `,
		       ` + inWindow + `,
		       ` + rebateAvailableOnSQL + `,
		       COALESCE((` + rebateAvailableOnSQL + `) <= NOW(), FALSE),
		       EXISTS (SELECT 1 FROM swap_claims sc WHERE sc.swap_event_id = sr.swap_event_id
		               AND sc.user_id = sr.user_id AND sc.status IN ('pending', 'verified')),
		       sr.reserved_until, sr.payout_id, COALESCE(p.venmo_username, ''), p.settled_at,
		       (SELECT CASE WHEN rr.user_id = sr.user_id THEN rl.receipt_id ELSE 0 END
		        FROM receipt_line_items rl JOIN receipts rr ON rr.id = rl.receipt_id
		        WHERE rl.review_swap_event_id = sr.swap_event_id AND ` + reviewWaitingSQL("rl") + `
		        ORDER BY rr.user_id = sr.user_id DESC, rl.id LIMIT 1)
		FROM swap_rebates sr
		JOIN brand_deals bd ON bd.id = sr.deal_id
		LEFT JOIN swap_events se ON se.id = sr.swap_event_id
		LEFT JOIN list_items li ON li.id = se.item_id AND li.` + householdClause + `
		LEFT JOIN payouts p ON p.id = sr.payout_id
		WHERE sr.user_id = ? AND sr.status <> 'duplicate'
	`
	// Placeholders in SQL order: the payable cutoff and the window (in the
	// SELECT list), then the join's, then the user.
	args := append([]interface{}{rebateHoldCutoff()}, windowArgs...)
	args = append(args, householdArgs...)
	args = append(args, session.UserID)

	query += " ORDER BY sr.created_at DESC"

	rows, err := s.db.Query(query, args...)
	if err != nil {
		dbError(w, err, "Failed to load earnings")
		return
	}
	defer rows.Close()

	transactions := []EarningTransaction{}
	var resp EarningsResponse

	for rows.Next() {
		var t EarningTransaction
		var payable, listed, holdOver, receiptIn bool
		var availableOn, receiptDue, settledAt sql.NullString
		var payoutID, reviewReceipt sql.NullInt64
		if err := rows.Scan(&t.ID, &t.OfferBrand, &t.OfferProduct, &t.CompetitorProduct,
			&t.OriginalItemName, &t.AmountCents, &t.Status, &t.CreatedAt, &t.AttachmentPath,
			&t.VerifiedAmountCents, &t.VerifiedAt, &t.DealType,
			&payable, &listed, &availableOn, &holdOver, &receiptIn, &receiptDue, &payoutID, &t.SentTo, &settledAt, &reviewReceipt); err != nil {
			// A failed read is an error, never a $0.00 the header would show as true.
			dbError(w, err, "Failed to load earnings")
			return
		}
		t.PayoutID = payoutID.Int64
		t.State = rebateState(t.Status, payable, availableOn.Valid, holdOver, receiptIn)
		// A receipt is in and a line of it waits for an OK in the check-item
		// review, so no other receipt is needed. The shopper who sent it
		// answers it: their own receipt is needs_ok, with the receipt to
		// open (its id); a housemate's (0) waits for the housemate.
		if reviewReceipt.Valid && (t.State == "needs_receipt" || t.State == "checking") {
			t.State = "checking"
			if reviewReceipt.Int64 > 0 {
				t.State = "needs_ok"
				t.ReviewReceiptID = int(reviewReceipt.Int64)
			}
		}
		switch t.State {
		case "checked":
			t.AvailableOn = availableOn.String
		case "needs_receipt":
			if t.Status == "pending_purchase" {
				t.ReceiptDue = receiptDue.String
			}
		case "paid":
			t.PaidAt = settledAt.String
		}
		listed = listed && len(transactions) < earningsListMax
		if listed {
			transactions = append(transactions, t)
		}
		if t.State == "ended" {
			// Listed, but worth nothing: the swap ended before the receipt
			// came in (PANEL-C). Not in any total.
			continue
		}
		switch t.State {
		case "needs_receipt":
			resp.NeedsReceiptCents += t.AmountCents
			resp.ComingCents += t.AmountCents
		case "needs_ok", "checking", "checked", "waiting_funding":
			resp.ComingCents += t.AmountCents
		case "available":
			resp.AvailableCents += t.AmountCents
		case "sending":
			resp.SendingCents += t.AmountCents
		}
		if listed {
			resp.TotalCents += t.AmountCents
			switch t.State {
			case "needs_receipt", "needs_ok", "checking", "checked", "waiting_funding":
				resp.PendingCents += t.AmountCents
			case "paid":
				// Only a confirmed transfer is Paid (row 46: issued is not paid).
				resp.PaidCents += t.AmountCents
			}
		}
	}
	if err := rows.Err(); err != nil {
		dbError(w, err, "Failed to load earnings")
		return
	}

	// The shopper who sent a receipt answers its questions, whoever's swap a
	// line is for (ChatGPT re-check item 8): Home counts every line on their
	// receipts waiting for their OK on a swap still open, and opens the oldest
	// such receipt. It also says while a receipt they sent is still being
	// read, so the app checks again when the read is done.
	var okReceipt sql.NullInt64
	if err := s.db.QueryRow(`SELECT COUNT(*), MIN(rl.receipt_id),
			EXISTS (SELECT 1 FROM receipt_uploads ru WHERE ru.user_id = ? AND ru.pending_until > NOW())
		FROM receipt_line_items rl JOIN receipts rr ON rr.id = rl.receipt_id
		WHERE rr.user_id = ? AND `+reviewWaitingSQL("rl")+`
		  AND NOT EXISTS (SELECT 1 FROM swap_claims sc WHERE sc.swap_event_id = rl.review_swap_event_id AND sc.status = 'verified')
		  AND NOT EXISTS (SELECT 1 FROM swap_rebates xr WHERE xr.swap_event_id = rl.review_swap_event_id
		                  AND xr.status NOT IN ('pending', 'pending_purchase'))`,
		session.UserID, session.UserID).Scan(&resp.NeedsOKCount, &okReceipt, &resp.ReceiptsReading); err != nil {
		dbError(w, err, "Failed to load earnings")
		return
	}
	resp.NeedsOKReceiptID = int(okReceipt.Int64)

	if err := s.db.QueryRow("SELECT COALESCE(venmo_username,'') FROM users WHERE id = ?", session.UserID).Scan(&resp.VenmoUsername); err != nil && err != sql.ErrNoRows {
		log.Printf("[earnings] venmo username: %v", err)
	}
	resp.LastPayout, resp.Celebrate = loadPayoutSummaries(s.db, session.UserID)
	resp.FailedPayouts = loadFailedPayouts(s.db, session.UserID)
	resp.CashoutEnabled = s.config.ShopperCashoutEnabled
	resp.Transactions = transactions
	resp.DisplayAmount = fmt.Sprintf("$%d.%02d", resp.TotalCents/100, resp.TotalCents%100)
	writeJSON(w, http.StatusOK, resp)
}

// earningsListMax caps the listed activity rows (not the balances).
const earningsListMax = 200

// rebateState is the one word the Balance page shows for a rebate:
// needs_receipt (coming, the shopper must add a receipt), checked (coming,
// the receipt proved it; no action needed until available_on), available
// (due and in no payout), sending (in a payout not yet confirmed), paid
// (the transfer was confirmed), ended (no rebate), waiting_funding (coming:
// proven and past its hold, but the brand has not funded it yet, so no date
// is promised), or checking (coming: a receipt is in and Penny is checking
// it, so no receipt is needed).
func rebateState(status string, payable, proven, holdOver, receiptIn bool) string {
	switch {
	case status == "ended":
		return "ended"
	case status == "paid":
		return "paid"
	case status == "issued":
		return "sending"
	case payable:
		return "available"
	case (status == "verified" || (status == "pending" && proven)) && holdOver:
		return "waiting_funding"
	case status == "verified" || (status == "pending" && proven):
		return "checked"
	case receiptIn:
		return "checking"
	default:
		return "needs_receipt"
	}
}

// handleEarningsUpload handles POST /api/earnings/{id}/upload — multipart file upload.
func (s *Server) handleEarningsUpload(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	// Rate limit: 5 uploads per hour per user
	if checkRateLimitBucket(&s.earningsUploadLimiter, session.UserID, time.Hour, 5) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Upload rate limit exceeded"})
		return
	}

	// Parse rebate ID from path: /api/earnings/{id}/upload
	path := strings.TrimPrefix(r.URL.Path, "/api/earnings/")
	idStr := strings.TrimSuffix(path, "/upload")
	rebateID, err := strconv.Atoi(idStr)
	if err != nil || rebateID <= 0 {
		writeBadRequest(w, "Invalid rebate ID")
		return
	}

	// Verify ownership
	var ownerID string
	err = s.db.QueryRow("SELECT user_id FROM swap_rebates WHERE id = ?", rebateID).Scan(&ownerID)
	if err == sql.ErrNoRows {
		writeNotFound(w, "Rebate not found")
		return
	}
	if err != nil {
		dbError(w, err, "Failed to verify rebate")
		return
	}
	if ownerID != session.UserID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Not your rebate"})
		return
	}

	// Limit request body to 5MB
	r.Body = http.MaxBytesReader(w, r.Body, 5*1024*1024)

	// Parse multipart file
	if err := r.ParseMultipartForm(5 << 20); err != nil {
		writeBadRequest(w, "File too large or invalid form")
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		writeBadRequest(w, "No file provided")
		return
	}
	defer file.Close()

	// Validate content type
	ct := header.Header.Get("Content-Type")
	if ct == "" {
		// Sniff from extension
		ext := strings.ToLower(filepath.Ext(header.Filename))
		switch ext {
		case ".jpg", ".jpeg":
			ct = "image/jpeg"
		case ".png":
			ct = "image/png"
		case ".pdf":
			ct = "application/pdf"
		case ".webp":
			ct = "image/webp"
		case ".heic":
			ct = "image/heic"
		}
	}
	allowedTypes := map[string]bool{
		"image/jpeg":      true,
		"image/png":       true,
		"image/webp":      true,
		"image/heic":      true,
		"application/pdf": true,
	}
	if !allowedTypes[ct] {
		writeBadRequest(w, "Invalid file type. Must be image or PDF.")
		return
	}

	// Determine upload directory
	uploadDir := earningsAttachmentsDir
	if err := os.MkdirAll(uploadDir, 0755); err != nil {
		dbError(w, err, "Upload failed")
		return
	}

	// Save file with unique name
	ext := filepath.Ext(header.Filename)
	if ext == "" {
		switch ct {
		case "image/jpeg":
			ext = ".jpg"
		case "image/png":
			ext = ".png"
		case "application/pdf":
			ext = ".pdf"
		case "image/webp":
			ext = ".webp"
		case "image/heic":
			ext = ".heic"
		}
	}
	filename := fmt.Sprintf("rebate_%d_%d%s", rebateID, time.Now().UnixMilli(), ext)
	savePath := filepath.Join(uploadDir, filename)

	dst, err := os.Create(savePath)
	if err != nil {
		dbError(w, err, "Upload failed")
		return
	}
	defer dst.Close()

	if _, err := io.Copy(dst, file); err != nil {
		dbError(w, err, "Upload failed")
		return
	}

	// Update attachment_path in database
	if _, err := s.db.Exec("UPDATE swap_rebates SET attachment_path = ? WHERE id = ?", savePath, rebateID); err != nil {
		dbError(w, err, "Upload saved but DB update failed")
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success":         true,
		"attachment_path": savePath,
	})
}
