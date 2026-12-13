package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Receipt rate limiters, per user. A slot is a scan that used the verdict:
// receiptSlotsPerDay a day and receiptSlotsPerWeek a week. A scan whose
// verdict failed on the provider's side (receipt_unverified) gives its slot
// back, so the attempt limiters bound the AI calls themselves: at most
// receiptAttemptsPerDay verdict calls a day and receiptAttemptsPerWeek a week,
// whatever their outcome, so a burst of scans that each fail verification
// still stops.
var (
	receiptDayLimiter         sync.Map
	receiptWeekLimiter        sync.Map
	receiptAttemptLimiter     sync.Map
	receiptAttemptWeekLimiter sync.Map
)

const (
	receiptSlotsPerDay     = 3
	receiptSlotsPerWeek    = 10
	receiptAttemptsPerDay  = 10
	receiptAttemptsPerWeek = 20
)

// =============================================================================
// GET /api/receipts — list user's receipts
// =============================================================================

func (s *Server) handleReceipts(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.getReceipts(w, session)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
	}
}

func (s *Server) getReceipts(w http.ResponseWriter, session Session) {
	rows, err := s.db.Query(`
		SELECT id, image_hash, items_found, items_matched, store_name, transaction_date,
			   total_cents, status, swaps_verified, created_at
		FROM receipts WHERE user_id = ? ORDER BY created_at DESC LIMIT 50`,
		session.UserID)
	if err != nil {
		dbError(w, err, "Failed to load receipts")
		return
	}
	defer rows.Close()

	type receiptSummary struct {
		ID              int    `json:"id"`
		ImageHash       string `json:"image_hash"`
		ItemsFound      int    `json:"items_found"`
		ItemsMatched    int    `json:"items_matched"`
		StoreName       string `json:"store_name"`
		TransactionDate string `json:"transaction_date"`
		TotalCents      int    `json:"total_cents"`
		Status          string `json:"status"`
		SwapsVerified   int    `json:"swaps_verified"`
		CreatedAt       string `json:"created_at"`
	}
	receipts := []receiptSummary{}
	for rows.Next() {
		var r receiptSummary
		rows.Scan(&r.ID, &r.ImageHash, &r.ItemsFound, &r.ItemsMatched,
			&r.StoreName, &r.TransactionDate, &r.TotalCents, &r.Status,
			&r.SwapsVerified, &r.CreatedAt)
		receipts = append(receipts, r)
	}
	writeJSON(w, http.StatusOK, receipts)
}

// =============================================================================
// GET /api/receipts/{id}/items — line items for a receipt
// =============================================================================

func (s *Server) handleReceiptItems(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/receipts/")
	parts := strings.Split(path, "/")
	if len(parts) < 2 || parts[1] != "items" {
		writeBadRequest(w, "Invalid path")
		return
	}
	receiptID, err := strconv.Atoi(parts[0])
	if err != nil {
		writeBadRequest(w, "Invalid receipt ID")
		return
	}

	// Verify ownership
	var ownerID string
	if err := s.db.QueryRow("SELECT user_id FROM receipts WHERE id = ?", receiptID).Scan(&ownerID); err != nil || ownerID != session.UserID {
		writeNotFound(w, "Receipt not found")
		return
	}

	rows, err := s.db.Query(`
		SELECT id, raw_text, price_cents, quantity, COALESCE(matched_item_id, 0),
			   matched_name, confidence
		FROM receipt_line_items WHERE receipt_id = ? ORDER BY id`,
		receiptID)
	if err != nil {
		dbError(w, err, "Failed to load items")
		return
	}
	defer rows.Close()

	type lineItem struct {
		ID            int    `json:"id"`
		RawText       string `json:"raw_text"`
		PriceCents    int    `json:"price_cents"`
		Quantity      int    `json:"quantity"`
		MatchedItemID int    `json:"matched_item_id,omitempty"`
		MatchedName   string `json:"matched_name,omitempty"`
		Confidence    string `json:"confidence"`
	}
	items := []lineItem{}
	for rows.Next() {
		var li lineItem
		rows.Scan(&li.ID, &li.RawText, &li.PriceCents, &li.Quantity,
			&li.MatchedItemID, &li.MatchedName, &li.Confidence)
		items = append(items, li)
	}
	writeJSON(w, http.StatusOK, items)
}

// =============================================================================
// POST /api/receipts/{id}/confirm — user confirms low-confidence matches
// =============================================================================

func (s *Server) handleReceiptConfirm(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/receipts/")
	parts := strings.Split(path, "/")
	if len(parts) < 2 || parts[1] != "confirm" {
		writeBadRequest(w, "Invalid path")
		return
	}
	receiptID, err := strconv.Atoi(parts[0])
	if err != nil {
		writeBadRequest(w, "Invalid receipt ID")
		return
	}

	// Verify ownership
	var ownerID string
	if err := s.db.QueryRow("SELECT user_id FROM receipts WHERE id = ?", receiptID).Scan(&ownerID); err != nil || ownerID != session.UserID {
		writeNotFound(w, "Receipt not found")
		return
	}

	// Server-side rate limit, consumed only after ownership passes so nobody
	// can burn another user's quota.
	if checkRateLimitBucket(&s.earningsUploadLimiter, "rc_"+session.UserID, time.Hour, 30) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many confirmations. Try again later."})
		return
	}

	var req struct {
		Confirmations []struct {
			LineItemID int  `json:"line_item_id"`
			Confirmed  bool `json:"confirmed"`
			// MatchedName is still decoded so old clients keep working, but it
			// is ignored: a confirmation can only promote the server's own
			// match. Trusting it let a user name any offer and self-verify.
			MatchedName string `json:"matched_name,omitempty"`
		} `json:"confirmations"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to confirm receipt")
		return
	}
	defer tx.Rollback()

	var storeName string
	tx.QueryRow("SELECT store_name FROM receipts WHERE id = ?", receiptID).Scan(&storeName)

	confirmed := 0
	for _, c := range req.Confirmations {
		if c.Confirmed {
			// Promote the server's own match, once. The conditional UPDATE is
			// the idempotency guard: a replay, a line on another receipt, or a
			// line with no server match affects zero rows.
			res, err := tx.Exec(`UPDATE receipt_line_items SET confidence = 'high'
				WHERE id = ? AND receipt_id = ? AND matched_name != '' AND confidence IN ('low','medium')`,
				c.LineItemID, receiptID)
			if err != nil {
				dbError(w, err, "Failed to confirm receipt")
				return
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				continue
			}
			confirmed++

			// Feed the abbreviation database (the flywheel) with the server's
			// values only, read from this receipt's own line.
			var rawText, matchedName string
			if err := tx.QueryRow("SELECT raw_text, matched_name FROM receipt_line_items WHERE id = ? AND receipt_id = ?",
				c.LineItemID, receiptID).Scan(&rawText, &matchedName); err != nil {
				dbError(w, err, "Failed to confirm receipt")
				return
			}
			if rawText != "" && matchedName != "" {
				if _, err := tx.Exec(`INSERT INTO retailer_abbreviations (abbreviation, full_name, retailer, confirmations)
					VALUES (?, ?, ?, 1)
					ON CONFLICT(abbreviation, retailer) DO UPDATE SET confirmations = retailer_abbreviations.confirmations + 1`,
					strings.ToUpper(rawText), matchedName, storeName); err != nil {
					dbError(w, err, "Failed to confirm receipt")
					return
				}
			}
		} else {
			// Clear the match
			if _, err := tx.Exec("UPDATE receipt_line_items SET matched_item_id = NULL, matched_name = '', confidence = 'rejected' WHERE id = ? AND receipt_id = ?",
				c.LineItemID, receiptID); err != nil {
				dbError(w, err, "Failed to confirm receipt")
				return
			}
		}
	}
	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to confirm receipt")
		return
	}

	// Recount matched items
	var matchedCount int
	s.db.QueryRow("SELECT COUNT(*) FROM receipt_line_items WHERE receipt_id = ? AND confidence IN ('high', 'medium')", receiptID).Scan(&matchedCount)
	s.db.Exec("UPDATE receipts SET items_matched = ? WHERE id = ?", matchedCount, receiptID)

	// Now verify any swap purchases
	swapsVerified := s.verifySwapPurchases(session.UserID, receiptID)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"confirmed":      confirmed,
		"total_matched":  matchedCount,
		"swaps_verified": swapsVerified,
	})
}

// =============================================================================
// SWAP PURCHASE VERIFICATION
// =============================================================================

// verifySwapPurchases writes a verified swap claim for each of userID's
// accepted, unverified swaps that a confirmed line on userID's own receipt
// names, and returns how many claims it wrote. Storage picks the winner (REB-6):
// idx_swap_claims_one_verified allows one verified claim per swap event and
// idx_swap_claims_one_per_line one per receipt line, so a replay, a second
// receipt, or a concurrent auto-verify and confirm write nothing more.
func (s *Server) verifySwapPurchases(userID string, receiptID int) int {
	// Find accepted swaps for this user that haven't been verified yet
	rows, err := s.db.Query(`
		SELECT se.id, se.deal_id, bd.offer_brand, bd.offer_product
		FROM swap_events se
		JOIN brand_deals bd ON se.deal_id = bd.id
		WHERE se.user_id = ? AND se.action = 'accepted'
		AND NOT EXISTS (SELECT 1 FROM swap_claims sc WHERE sc.swap_event_id = se.id AND sc.status = 'verified')
		ORDER BY se.id`,
		userID)
	if err != nil {
		return 0
	}
	defer rows.Close()

	type pendingSwap struct {
		eventID      int
		dealID       int
		offerBrand   string
		offerProduct string
	}
	var pending []pendingSwap
	for rows.Next() {
		var ps pendingSwap
		if err := rows.Scan(&ps.eventID, &ps.dealID, &ps.offerBrand, &ps.offerProduct); err != nil {
			return 0
		}
		pending = append(pending, ps)
	}
	if rows.Err() != nil || len(pending) == 0 {
		return 0
	}

	// Confirmed lines on this user's own receipt that no verified claim has
	// used yet.
	lineRows, err := s.db.Query(`
		SELECT rli.id, rli.matched_name FROM receipt_line_items rli
		JOIN receipts r ON r.id = rli.receipt_id AND r.user_id = ?
		WHERE rli.receipt_id = ? AND rli.confidence IN ('high', 'medium') AND rli.matched_name != ''
		  AND NOT EXISTS (SELECT 1 FROM swap_claims sc WHERE sc.line_item_id = rli.id AND sc.status = 'verified')
		ORDER BY rli.id`,
		userID, receiptID)
	if err != nil {
		return 0
	}
	defer lineRows.Close()

	type receiptLine struct {
		id   int
		name string
	}
	var lines []receiptLine
	for lineRows.Next() {
		var l receiptLine
		if err := lineRows.Scan(&l.id, &l.name); err != nil {
			return 0
		}
		l.name = strings.ToLower(l.name)
		lines = append(lines, l)
	}
	if lineRows.Err() != nil {
		return 0
	}

	used := map[int]bool{}
	verified := 0
	var claimedEvents []int
	for _, ps := range pending {
		// An empty brand or product matches nothing: strings.Contains(x, "")
		// is true for every line.
		productLower := strings.ToLower(strings.TrimSpace(ps.offerProduct))
		brandLower := strings.ToLower(strings.TrimSpace(ps.offerBrand))
		for _, line := range lines {
			if used[line.id] {
				continue
			}
			if !(productLower != "" && strings.Contains(line.name, productLower)) &&
				!(brandLower != "" && strings.Contains(line.name, brandLower)) {
				continue
			}
			// Create a swap claim with 30-day payout hold. A conflict means a
			// concurrent verify already claimed this swap or this line.
			payoutHeldUntil := time.Now().Add(30 * 24 * time.Hour).UTC().Format("2006-01-02 15:04:05")
			res, err := s.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, payout_held_until, line_item_id)
				VALUES (?, ?, ?, ?, 'verified', CURRENT_TIMESTAMP, ?, ?) ON CONFLICT DO NOTHING`,
				receiptID, ps.eventID, ps.dealID, userID, payoutHeldUntil, line.id)
			if err != nil {
				log.Printf("[receipt] swap claim insert failed for receipt %d: %v", receiptID, err)
				break
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				// Either this swap is now verified elsewhere (every further
				// line conflicts too) or this line was taken: try the next.
				continue
			}
			used[line.id] = true
			verified++
			claimedEvents = append(claimedEvents, ps.eventID)
			break
		}
	}

	if verified > 0 {
		// Count every verified claim on the receipt, not just this run's.
		s.db.Exec(`UPDATE receipts SET swaps_verified = (SELECT COUNT(*) FROM swap_claims WHERE receipt_id = ? AND status = 'verified')
			WHERE id = ?`, receiptID, receiptID)
		log.Printf("[receipt] verified %d swap purchases for user %s via receipt %d", verified, userID, receiptID)
	}

	// PANEL-C A0: a claim just written for a fully_free swap verifies that
	// swap's pending rebate here, in the same job; the client triggers
	// nothing. Only userID's own rebate for the claimed event is touched.
	for _, eventID := range claimedEvents {
		s.verifyFullyFreeRebatesForEvent(userID, eventID)
	}

	return verified
}

// verifyFullyFreeRebatesForEvent runs the fully_free verification for userID's
// pending_purchase rebate on swapEventID, if there is one. Verifying makes the
// rebate payable only through the admin payout rules; it sends nothing.
func (s *Server) verifyFullyFreeRebatesForEvent(userID string, swapEventID int) {
	rows, err := s.db.Query(
		`SELECT sr.id FROM swap_rebates sr JOIN brand_deals bd ON bd.id = sr.deal_id
		 WHERE sr.swap_event_id = ? AND sr.user_id = ? AND sr.status = 'pending_purchase' AND bd.deal_type = 'fully_free'`,
		swapEventID, userID)
	if err != nil {
		log.Printf("[receipt] fully_free rebate lookup for swap event %d failed: %v", swapEventID, err)
		return
	}
	var ids []int
	for rows.Next() {
		var id int
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		res, err := s.verifyFullyFreeRebate(userID, id)
		if err != nil {
			log.Printf("[receipt] fully_free verification of rebate %d failed: %v", id, err)
			continue
		}
		log.Printf("[receipt] fully_free rebate %d: outcome %d", id, res.outcome)
	}
}

// =============================================================================
// GET /api/receipts/claims — user's swap claims and payout status
// =============================================================================

func (s *Server) handleSwapClaims(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	rows, err := s.db.Query(`
		SELECT sc.id, sc.receipt_id, sc.deal_id, sc.status, sc.verified_at,
			   sc.payout_held_until, sc.created_at,
			   bd.offer_brand, bd.offer_product, bd.discount_cents
		FROM swap_claims sc
		JOIN brand_deals bd ON sc.deal_id = bd.id
		WHERE sc.user_id = ? AND sc.status <> 'duplicate'
		ORDER BY sc.created_at DESC LIMIT 50`, session.UserID)
	if err != nil {
		dbError(w, err, "Failed to load claims")
		return
	}
	defer rows.Close()

	type claim struct {
		ID              int    `json:"id"`
		ReceiptID       int    `json:"receipt_id"`
		DealID          int    `json:"deal_id"`
		Status          string `json:"status"`
		VerifiedAt      string `json:"verified_at"`
		PayoutHeldUntil string `json:"payout_held_until"`
		CreatedAt       string `json:"created_at"`
		OfferBrand      string `json:"offer_brand"`
		OfferProduct    string `json:"offer_product"`
		DiscountCents   int    `json:"discount_cents"`
	}
	claims := []claim{}
	for rows.Next() {
		var c claim
		rows.Scan(&c.ID, &c.ReceiptID, &c.DealID, &c.Status, &c.VerifiedAt,
			&c.PayoutHeldUntil, &c.CreatedAt, &c.OfferBrand, &c.OfferProduct, &c.DiscountCents)
		claims = append(claims, c)
	}
	writeJSON(w, http.StatusOK, claims)
}

// =============================================================================
// ENHANCED RECEIPT PROCESSING (called from parse handler)
// =============================================================================

// processReceiptEnhanced is called after the basic receipt parsing. It performs
// structured extraction, stores line items, and triggers swap verification.
func (s *Server) processReceiptEnhanced(userID string, receiptID int, matchedNames []string, images []string) {
	if s.config.AnthropicAPIKey == "" {
		return
	}

	// Structured extraction via Claude
	structured := s.extractReceiptStructure(images)
	if structured != nil {
		// Update receipt with structured data
		s.db.Exec(`UPDATE receipts SET store_name = ?, store_address = ?, transaction_date = ?,
			subtotal_cents = ?, tax_cents = ?, total_cents = ? WHERE id = ?`,
			structured.StoreName, structured.StoreAddress, structured.TransactionDate,
			structured.SubtotalCents, structured.TaxCents, structured.TotalCents, receiptID)

		// Store line items
		for _, li := range structured.LineItems {
			confidence := "low"
			var matchedName string
			var matchedItemID int

			// Try to match against abbreviation database first
			var abbrevName string
			err := s.db.QueryRow(
				"SELECT full_name FROM retailer_abbreviations WHERE abbreviation = ? AND confirmations >= 2 ORDER BY confirmations DESC LIMIT 1",
				strings.ToUpper(li.RawText)).Scan(&abbrevName)
			if err == nil && abbrevName != "" {
				matchedName = abbrevName
				confidence = "medium"
			}

			// Check against matched names from Claude
			for _, mn := range matchedNames {
				if strings.EqualFold(mn, li.RawText) || strings.Contains(strings.ToLower(li.RawText), strings.ToLower(mn)) {
					matchedName = mn
					confidence = "high"
					break
				}
			}

			s.db.Exec(`INSERT INTO receipt_line_items (receipt_id, raw_text, price_cents, quantity, matched_item_id, matched_name, confidence)
				VALUES (?, ?, ?, ?, NULLIF(?, 0), ?, ?)`,
				receiptID, li.RawText, li.PriceCents, li.Quantity, matchedItemID, matchedName, confidence)
		}
	}

	// Auto-verify swap purchases for high-confidence matches
	s.verifySwapPurchases(userID, receiptID)
}

type receiptStructure struct {
	StoreName       string            `json:"store_name"`
	StoreAddress    string            `json:"store_address"`
	TransactionDate string            `json:"transaction_date"`
	SubtotalCents   int               `json:"subtotal_cents"`
	TaxCents        int               `json:"tax_cents"`
	TotalCents      int               `json:"total_cents"`
	LineItems       []receiptLineItem `json:"line_items"`
}

type receiptLineItem struct {
	RawText    string `json:"raw_text"`
	PriceCents int    `json:"price_cents"`
	Quantity   int    `json:"quantity"`
}

func (s *Server) extractReceiptStructure(images []string) *receiptStructure {
	systemPrompt := `You are a receipt parser. Extract structured data from this receipt photo.

Return ONLY a JSON object with this exact structure:
{
  "store_name": "Store Name",
  "store_address": "123 Main St, City, State",
  "transaction_date": "2026-03-07",
  "subtotal_cents": 2499,
  "tax_cents": 200,
  "total_cents": 2699,
  "line_items": [
    {"raw_text": "ORG WHOLE MLK", "price_cents": 599, "quantity": 1},
    {"raw_text": "EGGS LG 12CT", "price_cents": 349, "quantity": 2}
  ]
}

Rules:
- price_cents is the price in cents (e.g. $5.99 = 599)
- quantity defaults to 1 unless specified on the receipt
- raw_text should be EXACTLY as printed on the receipt
- transaction_date in YYYY-MM-DD format
- If you can't determine a value, use empty string or 0
- Return ONLY the JSON, no markdown, no code fences` + injectionBoundaryNotice

	var contentBlocks []map[string]interface{}
	for _, img := range images {
		mediaType := "image/jpeg"
		b64Data := img
		if strings.HasPrefix(img, "data:") {
			if idx := strings.Index(img, ";base64,"); idx > 0 {
				mediaType = img[5:idx]
				b64Data = img[idx+8:]
			}
		}
		contentBlocks = append(contentBlocks, map[string]interface{}{
			"type": "image",
			"source": map[string]string{
				"type":       "base64",
				"media_type": mediaType,
				"data":       b64Data,
			},
		})
	}
	contentBlocks = append(contentBlocks, map[string]interface{}{
		"type": "text",
		"text": "Extract all structured data from this receipt.",
	})

	// Anthropic only, like the verdict: these line items decide swap money,
	// so no fallback provider reads the receipt. A failure leaves the receipt
	// without line items, as an Anthropic outage always has. The logs carry
	// the failure class and sizes, never receipt text.
	if s.config.AnthropicAPIKey == "" {
		return nil
	}
	text, err := callAnthropic(s.config.AnthropicAPIKey, anthropicModels[Hard], systemPrompt, contentBlocks, 4096)
	if err != nil {
		var pe *providerError
		status := 0
		if errors.As(err, &pe) {
			status = pe.Status
		}
		log.Printf("[receipt] structured extraction failed (class=%s status=%d)", aiFailureClass(err), status)
		return nil
	}
	text = stripCodeFence(text)
	text = sanitizeAIOutput(text)

	var result receiptStructure
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		log.Printf("[receipt] structured extraction reply is not the expected JSON (%d bytes)", len(text))
		return nil
	}
	// Sanitize extracted string fields
	result.StoreName = stripHTML(result.StoreName)
	result.StoreAddress = stripHTML(result.StoreAddress)
	if len(result.StoreName) > 200 {
		result.StoreName = result.StoreName[:200]
	}
	if len(result.StoreAddress) > 500 {
		result.StoreAddress = result.StoreAddress[:500]
	}
	for i := range result.LineItems {
		result.LineItems[i].RawText = stripHTML(result.LineItems[i].RawText)
		if len(result.LineItems[i].RawText) > 200 {
			result.LineItems[i].RawText = result.LineItems[i].RawText[:200]
		}
	}
	return &result
}

// handleReceiptRouting routes /api/receipts/{id}/items and /api/receipts/{id}/confirm
func (s *Server) handleReceiptRouting(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/receipts/")
	if path == "claims" {
		s.handleSwapClaims(w, r)
		return
	}
	parts := strings.Split(path, "/")
	if len(parts) >= 2 {
		switch parts[1] {
		case "items":
			s.handleReceiptItems(w, r)
			return
		case "confirm":
			s.handleReceiptConfirm(w, r)
			return
		}
	}
	writeNotFound(w, "Not found")
}

// receiptSlot is one reserved scan; releaseReceiptSlot gives it back once.
type receiptSlot struct {
	at       time.Time
	released bool
}

// recentTimes returns key's entries in store younger than window.
func recentTimes(store *sync.Map, key string, window time.Duration, now time.Time) []time.Time {
	raw, ok := store.Load(key)
	if !ok {
		return nil
	}
	times := raw.([]time.Time)
	recent := make([]time.Time, 0, len(times))
	for _, t := range times {
		if now.Sub(t) < window {
			recent = append(recent, t)
		}
	}
	return recent
}

// reserveReceiptSlot checks the attempt and slot limits together and,
// only when all three allow the scan, records it in each, under one lock, so
// concurrent scans cannot pass a limit between check and record. It returns
// the reservation, or blocked = true.
func reserveReceiptSlot(userID string) (*receiptSlot, bool) {
	key := fmt.Sprintf("receipt_%s", userID)
	rateLimitMu.Lock()
	defer rateLimitMu.Unlock()
	now := time.Now()
	attempts := recentTimes(&receiptAttemptLimiter, key, 24*time.Hour, now)
	weekAttempts := recentTimes(&receiptAttemptWeekLimiter, key, 7*24*time.Hour, now)
	day := recentTimes(&receiptDayLimiter, key, 24*time.Hour, now)
	week := recentTimes(&receiptWeekLimiter, key, 7*24*time.Hour, now)
	if len(attempts) >= receiptAttemptsPerDay || len(weekAttempts) >= receiptAttemptsPerWeek ||
		len(day) >= receiptSlotsPerDay || len(week) >= receiptSlotsPerWeek {
		return nil, true
	}
	receiptAttemptLimiter.Store(key, append(attempts, now))
	receiptAttemptWeekLimiter.Store(key, append(weekAttempts, now))
	receiptDayLimiter.Store(key, append(day, now))
	receiptWeekLimiter.Store(key, append(week, now))
	return &receiptSlot{at: now}, false
}

// receiptFailureIsProviderSide reports whether a receipt_unverified error was
// the provider's or its account's fault, not the image's: a transport error or
// timeout, or a providerError that is not a refusal and is billing, auth,
// model or transient. A refusal, a request-class 4xx, an unusable reply, or a
// bare receipt_unverified is something the uploaded image can cause, so it
// keeps its slot.
func receiptFailureIsProviderSide(err error) bool {
	var pe *providerError
	if errors.As(err, &pe) {
		switch aiFailureClass(err) {
		case aiClassBilling, aiClassAuth, aiClassModel, "transient":
			return true
		}
		return false
	}
	var ne net.Error
	return errors.As(err, &ne)
}

// releaseReceiptSlot gives back a day and week slot taken by
// reserveReceiptSlot, once. The attempt stays counted.
func releaseReceiptSlot(userID string, slot *receiptSlot) {
	if slot == nil {
		return
	}
	key := fmt.Sprintf("receipt_%s", userID)
	rateLimitMu.Lock()
	defer rateLimitMu.Unlock()
	if slot.released {
		return
	}
	slot.released = true
	for _, store := range []*sync.Map{&receiptDayLimiter, &receiptWeekLimiter} {
		raw, ok := store.Load(key)
		if !ok {
			continue
		}
		times := raw.([]time.Time)
		for i, t := range times {
			if t.Equal(slot.at) {
				kept := append(append(make([]time.Time, 0, len(times)-1), times[:i]...), times[i+1:]...)
				store.Store(key, kept)
				break
			}
		}
	}
}
