package main

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	tail := strings.TrimPrefix(r.URL.Path, "/api/list")
	tail = strings.Trim(tail, "/")

	if tail == "parse" && r.Method == http.MethodPost {
		s.handleParseAndAdd(w, r)
		return
	}

	if tail == "" {
		switch r.Method {
		case http.MethodGet:
			s.handleListGet(w, r)
		case http.MethodPost:
			s.handleListAdd(w, r)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		}
		return
	}

	parts := strings.Split(tail, "/")
	id, err := strconv.Atoi(parts[0])
	if err != nil {
		writeBadRequest(w, "Invalid ID")
		return
	}

	if len(parts) == 2 && parts[1] == "toggle" && r.Method == http.MethodPatch {
		s.handleListToggle(w, r, id)
		return
	}

	if len(parts) == 2 && parts[1] == "urgent" && r.Method == http.MethodPatch {
		s.handleListUrgent(w, r, id)
		return
	}

	if len(parts) == 2 && parts[1] == "claim" && r.Method == http.MethodPatch {
		s.handleListClaim(w, r, id)
		return
	}

	if len(parts) == 2 && parts[1] == "history" && r.Method == http.MethodGet {
		s.handleItemHistory(w, r, id)
		return
	}

	if len(parts) == 1 && r.Method == http.MethodPatch {
		s.handleListEdit(w, r, id)
		return
	}

	if len(parts) == 1 && r.Method == http.MethodDelete {
		s.handleListDelete(w, r, id)
		return
	}

	writeNotFound(w, "Not found")
}

// maxParseTextChars is the longest message POST /api/list/parse takes, counted in
// characters so a message in any script gets the same room. Pasted recipe text is
// the longest honest input; this leaves it room. The number is the panel's
// (2026-12-02) and awaits Andy's.
const maxParseTextChars = 8000

// parseTextTooLongMessage is the 400 body's error for text over maxParseTextChars.
const parseTextTooLongMessage = "That message is too long. Send it in smaller parts."

// handleParseAndAdd handles POST /api/list/parse
// Request:  { "text": "milk eggs sourdough chicken", "image": "data:image/jpeg;base64,..." }
// Response: ParseResponse with items, added count, and updated count
func (s *Server) handleParseAndAdd(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 10*1024*1024) // 10 MB limit

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	// Per-user rate limit: 30 parse requests per hour
	if checkRateLimitBucket(&s.parseLimiter, session.UserID, time.Hour, 30) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many requests — please wait a few minutes"})
		return
	}

	var req ParseAndAddRequest
	// Decode directly — don't use decodeJSON which would override our 10MB limit with 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		msg := "Invalid request body"
		if err.Error() == "http: request body too large" {
			msg = "Request too large"
		}
		writeBadRequest(w, msg)
		return
	}
	req.Text = strings.TrimSpace(req.Text)
	req.Image = strings.TrimSpace(req.Image)
	// Text goes to the model, which costs money, so a message has a size. This runs
	// after the session and the rate limit (an over-long request still counts against
	// both) and before every branch below, swap and receipt and image included.
	// It logs the length and never the text.
	if n := utf8.RuneCountInString(req.Text); n > maxParseTextChars {
		log.Printf("[parse] text too long for user %s: %d characters", session.UserID, n)
		writeBadRequest(w, parseTextTooLongMessage)
		return
	}
	// Merge: support both single image and images array
	images := req.Images
	if len(images) == 0 && req.Image != "" {
		images = []string{req.Image}
	}
	// Cap images to prevent memory exhaustion
	if len(images) > 5 {
		images = images[:5]
	}

	// Branch 1: Swap accept/decline — short-circuit before Claude call
	if req.SwapDealID > 0 {
		s.handleSwapAction(w, req, session)
		return
	}

	// Branch 2: Receipt photo — cross-reference receipt against list
	if req.IsReceipt && len(images) > 0 {
		s.handleReceiptScan(w, session, images, req.TripID)
		return
	}

	if req.Text == "" && len(images) == 0 {
		log.Printf("[parse] empty text and images")
		writeBadRequest(w, "Text or image is required")
		return
	}
	if s.config.AnthropicAPIKey == "" {
		log.Printf("[parse] no API key configured")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "AI parsing not configured"})
		return
	}

	log.Printf("Parsing grocery text for user %s: len=%d (images: %d)", session.UserID, len(req.Text), len(images))

	// Cache household IDs once for this request to avoid repeated queries
	hhIDs, _ := getHouseholdUserIDs(s.db, session.UserID)

	// Branch 3: Text-only — command parser with natural language operations
	if len(images) == 0 && req.Text != "" {
		s.handleTextCommand(w, r, session, req.Text, hhIDs)
		return
	}

	// Branch 4: Image-based item parsing
	s.handleImageParse(w, session, req.Text, images)
}

// handleListGet handles GET /api/list
func (s *Server) handleListGet(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	whereClause, whereArgs := householdItemsWhereClause(s.db, session.UserID)
	rows, err := s.db.Query(
		"SELECT "+listItemColumns+" FROM "+listItemJoins+" WHERE li."+whereClause+" ORDER BY li.name",
		whereArgs...,
	)
	if err != nil {
		dbError(w, err, "We couldn't load your list. Please try again.")
		return
	}
	defer rows.Close()

	items := []ListItem{}
	for rows.Next() {
		item, err := scanListItem(rows)
		if err != nil {
			log.Printf("Error scanning row: %v", err)
			continue
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		log.Printf("[list] row iteration error: %v", err)
	}

	writeJSON(w, http.StatusOK, items)
}

// handleListSwaps returns pending (un-actioned) swap offers for the user's list items.
// A swap is pending if it was offered but not yet accepted or declined, and its deal
// is still active, inside its starts_at..ends_at window and not out of budget
// (an offer the accept path would refuse is not shown). It applies swapEligible,
// the rule the offer and accept paths use, so an allergen declared or "Show
// sponsored deals" turned off after the offer withholds it, and it drops an
// offer whose item has since changed or left the household list. Budget uses
// the offer-time rule: a fully_free deal needs room for one more reservation
// (max rebate + platform fee), any other deal for one cent.
func (s *Server) handleListSwaps(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	swaps, err := s.livePendingSwaps(session.UserID, loadSwapViewer(s.db, session.UserID))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to load swaps"})
		return
	}
	writeJSON(w, http.StatusOK, swaps)
}

// livePendingSwaps returns userID's pending offers that would still be shown:
// unresolved, on an unchecked item of the household list at the revision the
// offer was made on, for a live deal with budget, and passing swapEligible.
// The restore endpoint returns them, and the offer path counts them for its
// cap on pending offers, so a hidden offer never blocks a new one.
func (s *Server) livePendingSwaps(userID string, viewer swapViewer) ([]PendingSwap, error) {
	swaps := []PendingSwap{}
	if !viewer.ok || !viewer.optedIn {
		return swaps, nil
	}

	whereClause, whereArgs := liveHouseholdItemsSQL("li.user_id", userID)
	args := append([]interface{}{userID}, whereArgs...)
	rows, err := s.db.Query(`
		SELECT se.item_id, se.deal_id,
		       bd.offer_brand, bd.offer_product, COALESCE(bd.competitor_product,''), bd.discount_cents,
		       bd.offer_price_cents, bd.competitor_price_cents,
		       bd.offer_size, bd.competitor_size,
		       bd.offer_unit_price, bd.competitor_unit_price,
		       bd.why_bullets, bd.allergen_notes,
		       bd.deal_type, bd.quantity_offered, bd.trial_product_name, bd.trial_size, bd.campaign_tag,
		       COALESCE(bd.ends_at,''), bd.require_verified_identity,
		       COALESCE(se.item_key, ''), li.name, COALESCE(li.brand, ''),
		       bd.max_rebate_cents, bd.receipt_grace_days
		FROM swap_events se
		JOIN brand_deals bd ON bd.id = se.deal_id
		JOIN list_items li ON li.id = se.item_id AND li.checked = 0
		WHERE se.user_id = ? AND se.action = 'offered'
		  AND bd.status = 'active'
		  AND (bd.starts_at <= datetime('now') OR bd.starts_at IS NULL)
		  AND (bd.ends_at IS NULL OR bd.ends_at >= datetime('now'))
		  AND `+s.dealOfferableSQL("bd")+`
		  AND NOT EXISTS (
		    SELECT 1 FROM swap_events se2
		    WHERE se2.user_id = se.user_id AND se2.deal_id = se.deal_id AND se2.item_id = se.item_id
		      AND se2.action IN ('accepted', 'declined')
		      AND se2.id > se.id
		  )
		  AND `+whereClause+`
		ORDER BY se.created_at DESC
	`, args...)
	if err != nil {
		return nil, err
	}
	type restored struct {
		ps                      PendingSwap
		requireVerifiedIdentity int
		itemKey                 string
		itemName, itemBrand     string
		graceDays               int
	}
	var found []restored
	for rows.Next() {
		var rs restored
		ps := &rs.ps
		var whyJSON, allergen string
		if err := rows.Scan(&ps.ItemID, &ps.DealID,
			&ps.OfferBrand, &ps.OfferProduct, &ps.CompetitorProduct, &ps.DiscountCents,
			&ps.OfferPriceCents, &ps.OriginalPriceCents,
			&ps.OfferSize, &ps.OriginalSize,
			&ps.OfferUnitPrice, &ps.OriginalUnitPrice,
			&whyJSON, &allergen,
			&ps.DealType, &ps.QuantityOffered, &ps.TrialProductName, &ps.TrialSize, &ps.CampaignTag,
			&ps.EndsAt, &rs.requireVerifiedIdentity, &rs.itemKey, &rs.itemName, &rs.itemBrand,
			&ps.MaxRebateCents, &rs.graceDays,
		); err != nil {
			log.Printf("[swaps] scan error: %v", err)
			continue
		}
		if whyJSON != "" && whyJSON != "[]" {
			json.Unmarshal([]byte(whyJSON), &ps.WhyBullets)
		}
		ps.AllergenWarning = allergen
		found = append(found, rs)
	}
	rows.Close()

	// The eligibility checks query too, so they run after the cursor closes.
	for _, rs := range found {
		ps := rs.ps
		// The offer stands only on the item revision it was made on.
		if rs.itemKey != offerItemKey(rs.itemName, rs.itemBrand) || !dealMatchesItem(ps.CompetitorProduct, rs.itemBrand, rs.itemName) {
			continue
		}
		if !swapEligible(s.db, userID, viewer, swapDealGate{
			id: ps.DealID, dealType: ps.DealType, allergenNotes: ps.AllergenWarning,
			offerProduct: ps.OfferProduct, offerBrand: ps.OfferBrand, trialProductName: ps.TrialProductName,
			requireVerifiedIdentity: rs.requireVerifiedIdentity,
		}) {
			continue
		}
		// Same rules as a fresh offer: a saving only at a lower unit price (FIX_LIST 47).
		ps.SavingsPercent = unitSavingsPercent(ps.OfferPriceCents, ps.OriginalPriceCents, ps.OfferSize, ps.OriginalSize, ps.OfferUnitPrice, ps.OriginalUnitPrice, false)
		ps.ReceiptBy = swapReceiptBy(time.Now().UTC(), ps.DealType, rs.graceDays, ps.EndsAt).Format(time.RFC3339)
		swaps = append(swaps, ps)
	}
	return swaps, nil
}

// handleListAdd handles POST /api/list
// Request: { "name": "Milk", "department": "Dairy & Eggs" }
func (s *Server) handleListAdd(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	var req ListAddRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeBadRequest(w, "Name is required")
		return
	}
	if len(req.Name) > 200 {
		writeBadRequest(w, "Item name is too long")
		return
	}
	if req.Department == "" {
		req.Department = "Other"
	}
	if req.Quantity < 1 {
		req.Quantity = 1
	}

	emoji := inferItemEmoji(req.Name, req.Department)
	item, _, err := upsertListItem(s.db, session.UserID, req.Name, "", req.Department, "", req.Quantity, "app", "", emoji)
	if err != nil {
		dbError(w, err, "We couldn't save your item right now. Please try again.")
		return
	}

	writeJSON(w, http.StatusCreated, item)
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}

// listStateRequest is the optional body of PATCH /api/list/{id}/toggle,
// /urgent and /claim. A nil field keeps the legacy flip; a set field names
// the target state, so a repeat or a second household member is a no-op.
type listStateRequest struct {
	Checked *bool `json:"checked"`
	Urgent  *bool `json:"urgent"`
	Claimed *bool `json:"claimed"`
	// The offline queue (Build req 7) adds these to a check-off. OpID makes a
	// replay apply once. Version is the item version the shopper saw: a change
	// someone made since wins (409, reason "version", with the current item).
	// UserID and HouseholdID name the account and household the op was queued
	// in; a session that is not both refuses it (409, reason "scope").
	OpID        string  `json:"op_id"`
	Version     *int    `json:"version"`
	UserID      *string `json:"user_id"`
	HouseholdID *int64  `json:"household_id"`
}

// maxOpIDLen bounds the client's operation id (a UUID is 36 characters).
const maxOpIDLen = 64

// checkOpsPerMinute caps check-off requests per user. A queue replaying a
// whole trip after a dead zone stays well under it; a 429 stays queued.
const checkOpsPerMinute = 240

type checkOpOutcome int

const (
	checkOpApplied   checkOpOutcome = iota // the state changed
	checkOpNoop                            // already in the wanted state
	checkOpDuplicate                       // this operation id was applied before
	checkOpConflict                        // changed by someone since the given version
	checkOpScope                           // queued under another account or household
	checkOpMissing                         // not an item of the caller's household (now)
)

// checkOp is one "set checked" request as applyCheckOp takes it.
type checkOp struct {
	target      bool
	opID        string
	version     *int
	userID      *string
	householdID *int64
}

// applyCheckOp sets checked in one transaction. Locks follow the app's one
// order, users rows before items: first the users rows of the caller and
// every housemate, FOR UPDATE in id order (lockHouseholdUsers, as swap accept
// does), so a join or leave by either of them waits, and so does a housemate's
// accept. Then it refuses an op queued under another account or household,
// locks the item, checks that its owner is the caller or a member of the
// caller's household, records the op id so a replay is a no-op, refuses a
// stale version and bumps the version. It returns the version the op
// committed at: for a replay, the one stored with the op, not whatever a
// housemate made since. A refused op is not recorded.
func (s *Server) applyCheckOp(callerID string, id int, op checkOp) (checkOpOutcome, int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	if err := lockHouseholdUsers(tx, callerID); err != nil {
		return 0, 0, err
	}
	// Read under the lock: a household change that committed while we waited counts.
	var household sql.NullInt64
	if err := tx.QueryRow("SELECT household_id FROM users WHERE id = ?", callerID).Scan(&household); err != nil {
		return 0, 0, err
	}
	if op.userID != nil && *op.userID != callerID {
		return checkOpScope, 0, nil
	}
	if op.householdID != nil && (!household.Valid || household.Int64 != *op.householdID) {
		return checkOpScope, 0, nil
	}

	var checked, current int
	var owner string
	err = tx.QueryRow("SELECT checked, version, user_id FROM list_items WHERE id = ? FOR NO KEY UPDATE", id).Scan(&checked, &current, &owner)
	if err == sql.ErrNoRows {
		return checkOpMissing, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	if owner != callerID {
		if !household.Valid {
			return checkOpMissing, 0, nil
		}
		// The owner's users row is locked above while they are a housemate, so
		// their leave cannot commit until this transaction ends.
		var one int
		err := tx.QueryRow("SELECT 1 FROM household_members WHERE household_id = ? AND user_id = ?", household.Int64, owner).Scan(&one)
		if err == sql.ErrNoRows {
			return checkOpMissing, 0, nil
		}
		if err != nil {
			return 0, 0, err
		}
	}

	if op.opID != "" {
		res, err := tx.Exec(
			"INSERT INTO list_item_ops (user_id, op_id, item_id) VALUES (?, ?, ?) ON CONFLICT DO NOTHING",
			callerID, op.opID, id,
		)
		if err != nil {
			return 0, 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, 0, err
		}
		if n == 0 {
			var committed sql.NullInt64
			if err := tx.QueryRow("SELECT result_version FROM list_item_ops WHERE user_id = ? AND op_id = ?", callerID, op.opID).Scan(&committed); err != nil {
				return 0, 0, err
			}
			return checkOpDuplicate, int(committed.Int64), nil
		}
	}

	outcome, result := checkOpNoop, current
	if (checked == 1) != op.target {
		if op.version != nil && *op.version != current {
			return checkOpConflict, 0, nil
		}
		if op.target {
			_, err = tx.Exec("UPDATE list_items SET checked = 1, checked_by = ?, checked_at = CURRENT_TIMESTAMP, version = version + 1 WHERE id = ?", callerID, id)
		} else {
			_, err = tx.Exec("UPDATE list_items SET checked = 0, checked_by = NULL, checked_at = NULL, version = version + 1 WHERE id = ?", id)
		}
		if err != nil {
			return 0, 0, err
		}
		outcome, result = checkOpApplied, current+1
	}
	if op.opID != "" {
		if _, err := tx.Exec("UPDATE list_item_ops SET result_version = ? WHERE user_id = ? AND op_id = ?", result, callerID, op.opID); err != nil {
			return 0, 0, err
		}
	}
	return outcome, result, tx.Commit()
}

// pruneListItemOps drops delivered check-off ops older than 30 days, past any
// offline queue's life. The hourly cleanup job runs it.
func pruneListItemOps(db dbExecer) {
	if _, err := db.Exec("DELETE FROM list_item_ops WHERE created_at < datetime('now', '-30 days')"); err != nil {
		log.Printf("[list-ops] prune failed: %v", err)
	}
}

// readListStateRequest reads the optional body of /urgent and /claim
// leniently: an empty, oversized or invalid body yields the zero struct
// (legacy flip), never a 400.
func readListStateRequest(w http.ResponseWriter, r *http.Request) listStateRequest {
	req, _ := readListStateRequestStrict(w, r)
	return req
}

// readListStateRequestStrict reads the body of a check-off. No body, or {},
// is the legacy flip. A body that is not a JSON object, a field of the wrong
// type, or an op field without "checked" is not ok: the caller answers 400
// rather than flip, because a retried flip undoes itself.
func readListStateRequestStrict(w http.ResponseWriter, r *http.Request) (listStateRequest, bool) {
	var req listStateRequest
	if r.Body == nil {
		return req, true
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if err != nil {
		return listStateRequest{}, false
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return req, true
	}
	if body[0] != '{' {
		return listStateRequest{}, false
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return listStateRequest{}, false
	}
	if req.Checked == nil && (req.OpID != "" || req.Version != nil || req.UserID != nil || req.HouseholdID != nil) {
		return listStateRequest{}, false
	}
	return req, true
}

// setListItemFlag atomically sets an integer flag column (checked or urgent)
// to target on a household item. Changed is true only when the stored value
// differed, so a repeat changes nothing.
func (s *Server) setListItemFlag(column string, target bool, id int, whereClause string, whereArgs []interface{}) (bool, error) {
	v := 0
	if target {
		v = 1
	}
	args := append([]interface{}{v, id, v}, whereArgs...)
	res, err := s.db.Exec(
		"UPDATE list_items SET "+column+" = ? WHERE id = ? AND "+column+" <> ? AND "+whereClause,
		args...,
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// handleListToggle handles PATCH /api/list/{id}/toggle
// Optional body {"checked": true|false} sets the state; no body flips it.
func (s *Server) handleListToggle(w http.ResponseWriter, r *http.Request, id int) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	req, ok := readListStateRequestStrict(w, r)
	if !ok || len(req.OpID) > maxOpIDLen {
		writeBadRequest(w, "Invalid request")
		return
	}
	if checkRateLimitBucket(&s.parseLimiter, "list-toggle:"+session.UserID, time.Minute, checkOpsPerMinute) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many changes at once. Please wait a moment."})
		return
	}

	changed := true
	var opVersion *int
	var err error
	if req.Checked == nil {
		// Legacy flip. The household is read on every request.
		whereClause, whereArgs := householdItemsWhereClause(s.db, session.UserID)
		toggleArgs := append([]interface{}{id}, whereArgs...)
		_, err = s.db.Exec(
			"UPDATE list_items SET checked = 1 - checked, version = version + 1, "+
				"checked_by = CASE WHEN checked = 0 THEN ? ELSE NULL END, "+
				"checked_at = CASE WHEN checked = 0 THEN CURRENT_TIMESTAMP ELSE NULL END "+
				"WHERE id = ? AND "+whereClause,
			append([]interface{}{session.UserID}, toggleArgs...)...,
		)
	} else {
		var outcome checkOpOutcome
		var committed int
		outcome, committed, err = s.applyCheckOp(session.UserID, id, checkOp{
			target: *req.Checked, opID: req.OpID, version: req.Version, userID: req.UserID, householdID: req.HouseholdID,
		})
		if err == nil {
			switch outcome {
			case checkOpMissing:
				writeNotFound(w, "Item not found")
				return
			case checkOpScope:
				writeJSON(w, http.StatusConflict, map[string]interface{}{
					"error":  "This change was made for another account or household.",
					"reason": "scope",
				})
				return
			case checkOpConflict:
				current, gerr := getItemByID(s.db, id, session.UserID)
				if gerr != nil {
					writeNotFound(w, "Item not found")
					return
				}
				writeJSON(w, http.StatusConflict, map[string]interface{}{
					"error":  "This item changed on another phone.",
					"reason": "version",
					"item":   current,
				})
				return
			}
			changed = outcome == checkOpApplied
			if req.OpID != "" || req.Version != nil {
				opVersion = &committed
			}
		}
	}
	if err != nil {
		dbError(w, err, "We couldn't save your item right now. Please try again.")
		return
	}

	item, err := getItemByID(s.db, id, session.UserID)
	if err != nil {
		writeNotFound(w, "Item not found")
		return
	}

	if changed {
		action := "checked"
		if !item.Checked {
			action = "unchecked"
		}
		recordModification(s.db, id, session.UserID, action, "", "app")
	}

	// F3: Record department order event when item is checked (fire-and-forget)
	if changed && item.Checked && item.Department != "" {
		go func(db dbExecer, userID string, department string) {
			defer recoverBackground("departmentOrderEvent")
			// Aisle history is learning.
			if !learningOn(db, userID) {
				return
			}
			// Determine store from active shopping trip (if any)
			var storeName string
			var storeID sql.NullInt64
			db.QueryRow(
				"SELECT COALESCE(store_id, 0) FROM shopping_trips WHERE user_id = ? AND trip_date >= date('now', '-1 day') ORDER BY created_at DESC LIMIT 1",
				userID,
			).Scan(&storeID)
			if storeID.Valid && storeID.Int64 > 0 {
				db.QueryRow("SELECT COALESCE(name, '') FROM stores WHERE id = ?", storeID.Int64).Scan(&storeName)
			}

			tripDate := time.Now().Format("2006-01-02")
			_, err := db.Exec(
				"INSERT INTO department_order_events (user_id, store_name, department, checked_at, trip_date) VALUES (?, ?, ?, datetime('now'), ?)",
				userID, storeName, department, tripDate,
			)
			if err != nil {
				log.Printf("[dept-order] failed to record event for user %s: %v", userID, err)
			}
		}(s.db, session.UserID, item.Department)
	}

	item.OpVersion = opVersion
	writeJSON(w, http.StatusOK, item)
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}

// handleListUrgent handles PATCH /api/list/{id}/urgent
// Optional body {"urgent": true|false} sets the state; no body flips it.
func (s *Server) handleListUrgent(w http.ResponseWriter, r *http.Request, id int) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	req := readListStateRequest(w, r)

	whereClause, whereArgs := householdItemsWhereClause(s.db, session.UserID)
	changed := true
	var err error
	if req.Urgent == nil {
		urgentArgs := append([]interface{}{id}, whereArgs...)
		_, err = s.db.Exec(
			"UPDATE list_items SET urgent = 1 - urgent WHERE id = ? AND "+whereClause,
			urgentArgs...,
		)
	} else {
		changed, err = s.setListItemFlag("urgent", *req.Urgent, id, whereClause, whereArgs)
	}
	if err != nil {
		dbError(w, err, "We couldn't save your item right now. Please try again.")
		return
	}

	item, err := getItemByID(s.db, id, session.UserID)
	if err != nil {
		writeNotFound(w, "Item not found")
		return
	}

	if changed {
		action := "marked urgent"
		if !item.Urgent {
			action = "unmarked urgent"
		}
		recordModification(s.db, id, session.UserID, action, "", "app")
	}

	writeJSON(w, http.StatusOK, item)
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}

// handleListClaim handles PATCH /api/list/{id}/claim
// Optional body {"claimed": true|false} sets the state: true claims (a no-op
// when the caller already holds it), false releases only the caller's own
// claim. No body keeps the legacy toggle.
func (s *Server) handleListClaim(w http.ResponseWriter, r *http.Request, id int) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	req := readListStateRequest(w, r)

	// Check item exists in household
	item, err := getItemByID(s.db, id, session.UserID)
	if err != nil {
		writeNotFound(w, "Item not found")
		return
	}

	whereClause, whereArgs := householdItemsWhereClause(s.db, session.UserID)
	const claimSQL = "UPDATE list_items SET claimed_by = ?, claimed_at = CURRENT_TIMESTAMP WHERE id = ? AND "
	const releaseSQL = "UPDATE list_items SET claimed_by = NULL, claimed_at = NULL WHERE id = ? AND "
	var res sql.Result
	var action string
	switch {
	case req.Claimed == nil && item.ClaimedByID != nil && *item.ClaimedByID == session.UserID:
		// Legacy unclaim
		action = "unclaimed"
		res, err = s.db.Exec(releaseSQL+whereClause, append([]interface{}{id}, whereArgs...)...)
	case req.Claimed == nil:
		// Legacy claim (or override)
		action = "claimed"
		res, err = s.db.Exec(claimSQL+whereClause, append([]interface{}{session.UserID, id}, whereArgs...)...)
	case *req.Claimed:
		action = "claimed"
		args := append([]interface{}{session.UserID, id}, whereArgs...)
		args = append(args, session.UserID)
		res, err = s.db.Exec(claimSQL+whereClause+" AND (claimed_by IS NULL OR claimed_by <> ?)", args...)
	default:
		// Only the claimer releases.
		action = "unclaimed"
		args := append([]interface{}{id}, whereArgs...)
		args = append(args, session.UserID)
		res, err = s.db.Exec(releaseSQL+whereClause+" AND claimed_by = ?", args...)
	}
	if err != nil {
		dbError(w, err, "We couldn't save your item right now. Please try again.")
		return
	}
	n, err := res.RowsAffected()
	if err != nil {
		dbError(w, err, "We couldn't save your item right now. Please try again.")
		return
	}
	if n > 0 {
		recordModification(s.db, id, session.UserID, action, "", "app")
	}

	updated, err := getItemByID(s.db, id, session.UserID)
	if err != nil {
		writeNotFound(w, "Item not found")
		return
	}
	writeJSON(w, http.StatusOK, updated)
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}

// handleItemHistory handles GET /api/list/{id}/history
func (s *Server) handleItemHistory(w http.ResponseWriter, r *http.Request, id int) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	// Verify item belongs to household
	_, err := getItemByID(s.db, id, session.UserID)
	if err != nil {
		writeNotFound(w, "Item not found")
		return
	}

	rows, err := s.db.Query(
		"SELECT m.action, m.detail, m.source, m.created_at, COALESCE(u.name, '') FROM item_modifications m LEFT JOIN users u ON u.id = m.user_id WHERE m.item_id = ? ORDER BY m.created_at DESC",
		id,
	)
	if err != nil {
		dbError(w, err, "We couldn't load item history. Please try again.")
		return
	}
	defer rows.Close()

	type modification struct {
		Action    string `json:"action"`
		Detail    string `json:"detail"`
		Source    string `json:"source"`
		CreatedAt string `json:"created_at"`
		UserName  string `json:"user_name"`
	}
	var mods []modification
	for rows.Next() {
		var m modification
		var detail, source, userName sql.NullString
		if err := rows.Scan(&m.Action, &detail, &source, &m.CreatedAt, &userName); err != nil {
			continue
		}
		m.Detail = detail.String
		m.Source = source.String
		m.UserName = userName.String
		mods = append(mods, m)
	}
	if err := rows.Err(); err != nil {
		log.Printf("[history] row iteration error: %v", err)
	}
	if mods == nil {
		mods = []modification{}
	}

	writeJSON(w, http.StatusOK, mods)
}

// handleListEdit handles PATCH /api/list/{id}
// Request: { "name": "...", "brand": "...", "department": "...", "quantity": 1, "size": "..." } (all optional)
func (s *Server) handleListEdit(w http.ResponseWriter, r *http.Request, id int) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	var req ListEditRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	// Field caps match sanitizeParsedItems.
	if (req.Name != nil && len(strings.TrimSpace(*req.Name)) > 200) ||
		(req.Brand != nil && len(*req.Brand) > 100) ||
		(req.Size != nil && len(*req.Size) > 100) ||
		(req.Notes != nil && len(*req.Notes) > 500) {
		writeBadRequest(w, "That's too long. Please shorten it.")
		return
	}

	whereClause, whereArgs := householdItemsWhereClause(s.db, session.UserID)

	// Build a single UPDATE with only the fields that were provided
	var setClauses []string
	var setArgs []interface{}

	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			writeBadRequest(w, "Name cannot be empty")
			return
		}
		setClauses = append(setClauses, "name = ?")
		setArgs = append(setArgs, name)
	}
	if req.Brand != nil {
		setClauses = append(setClauses, "brand = ?")
		setArgs = append(setArgs, *req.Brand)
	}
	if req.Department != nil {
		setClauses = append(setClauses, "department = ?")
		setArgs = append(setArgs, *req.Department)
	}
	if req.Quantity != nil {
		qty := *req.Quantity
		if qty < 1 {
			qty = 1
		}
		setClauses = append(setClauses, "quantity = ?")
		setArgs = append(setArgs, qty)
	}
	if req.Size != nil {
		setClauses = append(setClauses, "size = ?")
		setArgs = append(setArgs, *req.Size)
	}
	if req.Notes != nil {
		setClauses = append(setClauses, "notes = ?")
		setArgs = append(setArgs, *req.Notes)
	}

	if len(setClauses) > 0 {
		query := "UPDATE list_items SET " + strings.Join(setClauses, ", ") + " WHERE id = ? AND " + whereClause
		args := append(setArgs, id)
		args = append(args, whereArgs...)
		res, err := s.db.Exec(query, args...)
		if err != nil {
			dbError(w, err, "We couldn't save your item right now. Please try again.")
			return
		}
		n, err := res.RowsAffected()
		if err != nil {
			dbError(w, err, "We couldn't save your item right now. Please try again.")
			return
		}
		if n == 0 {
			writeNotFound(w, "Item not found")
			return
		}
		recordModification(s.db, id, session.UserID, "updated", strings.Join(setClauses, ", "), "app")
	}

	item, err := getItemByID(s.db, id, session.UserID)
	if err != nil {
		writeNotFound(w, "Item not found")
		return
	}

	writeJSON(w, http.StatusOK, item)
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}

// handleListDelete handles DELETE /api/list/{id}
func (s *Server) handleListDelete(w http.ResponseWriter, r *http.Request, id int) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	// ON DELETE CASCADE handles item_modifications cleanup
	cond := "id = ?"
	args := []interface{}{id}
	// A swipe delete is sent after the Undo window and carries the version the
	// user saw. If a housemate changed the item meanwhile, it stays (409).
	version := r.URL.Query().Get("version")
	if version != "" {
		cond += " AND xmin::text = ?"
		args = append(args, version)
	}
	// The delete and the trip snapshot of a swapped item commit together, so
	// its rebate stays provable (Fable re-check item 5); the household is
	// read inside that transaction (final review F).
	deleted, err := s.deleteListItemsSavingTrip(session.UserID, cond, args...)
	if err != nil {
		dbError(w, err, "We couldn't remove that item. Please try again.")
		return
	}
	if deleted == 0 {
		if _, err := getItemByID(s.db, id, session.UserID); version != "" && err == nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "This item just changed, so it stayed on your list."})
			return
		}
		writeNotFound(w, "Item not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}

// =============================================================================
// DEPARTMENT ORDER
// =============================================================================

// getLearnedDepartmentOrder computes the learned department order for a user
// at a specific store based on their check-off history. Returns the sorted
// department list and true if enough data exists (>= 3 distinct trip dates),
// otherwise returns nil and false.
func getLearnedDepartmentOrder(db dbExecer, userID string, storeName string) ([]string, int, bool) {
	// Aisle history is learning: unused while "Learn from my choices" is off.
	if !learningOn(db, userID) {
		return nil, 0, false
	}
	// Count distinct trip dates for this user+store
	var tripCount int
	err := db.QueryRow(
		"SELECT COUNT(DISTINCT trip_date) FROM department_order_events WHERE user_id = ? AND store_name = ? AND trip_date != ''",
		userID, storeName,
	).Scan(&tripCount)
	if err != nil || tripCount < 3 {
		return nil, tripCount, false
	}

	// For each department, compute average position within each trip.
	// Within a trip (same trip_date), items are ordered by checked_at.
	// We use a window function to assign position within each trip, then average across trips.
	rows, err := db.Query(`
		WITH ranked AS (
			SELECT department, trip_date,
				ROW_NUMBER() OVER (PARTITION BY trip_date ORDER BY checked_at) as pos
			FROM department_order_events
			WHERE user_id = ? AND store_name = ? AND trip_date != ''
		),
		first_seen AS (
			SELECT department, trip_date, MIN(pos) as first_pos
			FROM ranked
			GROUP BY department, trip_date
		)
		SELECT department, AVG(first_pos) as avg_pos
		FROM first_seen
		GROUP BY department
		ORDER BY avg_pos
	`, userID, storeName)
	if err != nil {
		log.Printf("[dept-order] query error for user %s store %q: %v", userID, storeName, err)
		return nil, tripCount, false
	}
	defer rows.Close()

	var departments []string
	for rows.Next() {
		var dept string
		var avgPos float64
		if err := rows.Scan(&dept, &avgPos); err != nil {
			log.Printf("[dept-order] scan error: %v", err)
			continue
		}
		departments = append(departments, dept)
	}
	if err := rows.Err(); err != nil {
		log.Printf("[dept-order] row iteration error: %v", err)
	}

	if len(departments) == 0 {
		return nil, tripCount, false
	}

	return departments, tripCount, true
}

// handleDepartmentOrder handles GET /api/list/department-order?store=StoreName
func (s *Server) handleDepartmentOrder(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	storeName := r.URL.Query().Get("store")

	// Check if store_order_enabled is on for this user
	var storeOrderEnabled int
	if err := s.db.QueryRow(
		"SELECT COALESCE(store_order_enabled, 1) FROM users WHERE id = ?",
		session.UserID,
	).Scan(&storeOrderEnabled); err != nil {
		log.Printf("[dept-order] failed to read store_order_enabled for user %s: %v", session.UserID, err)
		storeOrderEnabled = 1
	}

	// If disabled, return alphabetical order of departments from user's list
	if storeOrderEnabled == 0 {
		departments := s.getAlphabeticalDepartments(session.UserID)
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"departments": departments,
			"learned":     false,
			"store":       storeName,
			"trips":       0,
		})
		return
	}

	departments, tripCount, learned := getLearnedDepartmentOrder(s.db, session.UserID, storeName)
	if !learned {
		departments = s.getAlphabeticalDepartments(session.UserID)
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"departments": departments,
			"learned":     false,
			"store":       storeName,
			"trips":       tripCount,
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"departments": departments,
		"learned":     true,
		"store":       storeName,
		"trips":       tripCount,
	})
}

// getAlphabeticalDepartments returns distinct departments from the user's active
// list items, sorted alphabetically. Used as fallback when learned order is unavailable.
func (s *Server) getAlphabeticalDepartments(userID string) []string {
	whereClause, whereArgs := householdItemsWhereClause(s.db, userID)
	rows, err := s.db.Query(
		"SELECT DISTINCT department FROM list_items WHERE "+whereClause+" AND checked = 0 ORDER BY department",
		whereArgs...,
	)
	if err != nil {
		return []string{}
	}
	defer rows.Close()

	var departments []string
	for rows.Next() {
		var dept string
		if rows.Scan(&dept) == nil && dept != "" {
			departments = append(departments, dept)
		}
	}
	if departments == nil {
		departments = []string{}
	}
	return departments
}

// handleListClear handles POST /api/list/clear
func (s *Server) handleListClear(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	if checkRateLimitBucket(&s.parseLimiter, "list-clear:"+session.UserID, time.Hour, clearsPerHour) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many requests — please wait a few minutes"})
		return
	}

	// If ?all=true, clear entire list (used by Penny chat "clear list" command)
	clearAll := r.URL.Query().Get("all") == "true"

	// An optional body {"ids": [...]} names the items the user saw when they
	// chose to clear. Only those are deleted, so an item a housemate added (or
	// unchecked) since then stays. No body, or no "ids", keeps the old
	// behaviour of clearing everything that matches.
	ids, hasIDs, ok := readClearIDs(w, r)
	if !ok {
		return
	}

	if hasIDs && len(ids) == 0 {
		writeJSON(w, http.StatusOK, clearResult(0))
		return
	}

	// Delete, stash and save the trip in one transaction: the stash holds
	// exactly the rows this request deleted, and the trip holds exactly the
	// accepted swaps on those rows (build requirement 5). A concurrent clear
	// by a housemate cannot delete the same row (the second DELETE skips rows
	// the first removed), so no item lands in two stashes or two trips. A
	// clear that deletes nothing leaves the previous stash in place and saves
	// no trip; a failed clear saves neither.
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "We couldn't clear your list. Please try again.")
		return
	}
	defer tx.Rollback()

	// Lock the household's users rows before any list item, the order accept,
	// check-off and delete use (users, then list_items), so a clear never
	// holds items while its trip snapshot waits for a housemate's row that a
	// housemate's clear or delete holds (ChatGPT re-check item 7).
	if err := lockHouseholdUsers(tx, session.UserID); err != nil {
		dbError(w, err, "We couldn't clear your list. Please try again.")
		return
	}
	if refuseDeletedAccount(w, tx, session.UserID) {
		return
	}

	// The household is read under its users locks (final review F), so a
	// shopper who has just left clears nothing of a former housemate's.
	whereClause, whereArgs := householdItemsWhereClause(tx, session.UserID)
	query := "DELETE FROM list_items WHERE " + whereClause
	args := append([]interface{}{}, whereArgs...)
	if !clearAll {
		query += " AND checked = 1"
	}
	if hasIDs {
		query += " AND id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + ")"
		for _, id := range ids {
			args = append(args, id)
		}
	}
	query += " RETURNING id, checked, name, COALESCE(brand,''), COALESCE(department,''), COALESCE(quantity,1), COALESCE(size,''), COALESCE(notes,'')"

	rows, err := tx.Query(query, args...)
	if err != nil {
		dbError(w, err, "We couldn't clear your list. Please try again.")
		return
	}
	var stashed []stashedItem
	var deletedIDs, bought []int
	for rows.Next() {
		var si stashedItem
		var id, checked int
		if err := rows.Scan(&id, &checked, &si.Name, &si.Brand, &si.Department, &si.Quantity, &si.Size, &si.Notes); err != nil {
			rows.Close()
			dbError(w, err, "We couldn't clear your list. Please try again.")
			return
		}
		stashed = append(stashed, si)
		deletedIDs = append(deletedIDs, id)
		if checked == 1 {
			bought = append(bought, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		dbError(w, err, "We couldn't clear your list. Please try again.")
		return
	}

	tripID, err := snapshotTripTx(tx, session.UserID, deletedIDs, bought)
	if err != nil {
		dbError(w, err, "We couldn't clear your list. Please try again.")
		return
	}

	if len(stashed) > 0 {
		stashJSON, err := json.Marshal(stashed)
		if err == nil {
			_, err = tx.Exec("UPDATE users SET last_cleared_items = ? WHERE id = ?", string(stashJSON), session.UserID)
		}
		if err != nil {
			dbError(w, err, "We couldn't clear your list. Please try again.")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		dbError(w, err, "We couldn't clear your list. Please try again.")
		return
	}

	writeJSON(w, http.StatusOK, clearResult(tripID))
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}

// stashedItem is one entry of users.last_cleared_items: an item a clear
// deleted, kept so Penny can restore it on "undo".
type stashedItem struct {
	Name       string `json:"name"`
	Brand      string `json:"brand"`
	Department string `json:"department"`
	Quantity   int    `json:"quantity"`
	Size       string `json:"size"`
	Notes      string `json:"notes"`
}

// maxClearIDs caps the ids one clear request may name.
const maxClearIDs = 2000

// clearsPerHour is the per-user limit on POST /api/list/clear.
const clearsPerHour = 60

// readClearIDs reads the optional {"ids": [...]} body of POST /api/list/clear.
// hasIDs is false when there is no body or the body has no "ids" key. On a
// malformed body it writes 400 and returns ok=false.
func readClearIDs(w http.ResponseWriter, r *http.Request) (ids []int64, hasIDs bool, ok bool) {
	if r.Body == nil {
		return nil, false, true
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024))
	if err != nil {
		writeBadRequest(w, "Request too large")
		return nil, false, false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, false, true
	}
	var body struct {
		IDs *[]int64 `json:"ids"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeBadRequest(w, "Invalid request body")
		return nil, false, false
	}
	if body.IDs == nil {
		return nil, false, true
	}
	if len(*body.IDs) > maxClearIDs {
		writeBadRequest(w, "Request too large")
		return nil, false, false
	}
	return *body.IDs, true, true
}

// restoreClearedStash puts the user's undo stash back on the list and
// empties the stash in one transaction, so the items and the stash land or
// fail together: an undo that is interrupted or fails part way restores
// nothing and keeps every item undoable. The row lock makes the take atomic:
// of two undos at once, one gets the items and the other finds the stash
// empty, so nothing is restored twice. A stash of '[]' or JSON null is
// nothing to restore (found is false). It returns the items added; one
// already on the list is merged and not counted.
func restoreClearedStash(db *PGDB, userID string) (added []ListItem, found bool, err error) {
	whereClause, whereArgs := householdItemsWhereClause(db, userID)
	tx, err := db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	var raw string
	if err := tx.QueryRow("SELECT COALESCE(last_cleared_items,'[]') FROM users WHERE id = ? FOR UPDATE", userID).Scan(&raw); err != nil {
		return nil, false, err
	}
	var stashed []ParsedItem
	if err := json.Unmarshal([]byte(raw), &stashed); err != nil || len(stashed) == 0 {
		return nil, false, err
	}
	var addedIDs []int
	for _, p := range stashed {
		if strings.TrimSpace(p.Name) == "" {
			continue
		}
		name := stripBrandFromName(p.Name, p.Brand)
		emoji := p.Emoji
		if emoji == "" {
			emoji = inferItemEmoji(name, p.Department)
		}
		id, isNew, err := upsertListItemTx(tx, whereClause, whereArgs, userID, name, p.Brand, p.Department, p.Size, p.Quantity, "app", p.Notes, emoji, true)
		if err != nil {
			log.Printf("[restore] user %s item %q: %v", userID, p.Name, err)
			return nil, true, err
		}
		if isNew {
			addedIDs = append(addedIDs, id)
		}
	}
	if _, err := tx.Exec("UPDATE users SET last_cleared_items = '[]' WHERE id = ?", userID); err != nil {
		return nil, true, err
	}
	if err := tx.Commit(); err != nil {
		return nil, true, err
	}
	for _, id := range addedIDs {
		if item, err := getItemByID(db, id, userID); err == nil {
			added = append(added, item)
		}
	}
	return added, true, nil
}

// handleListRestore handles POST /api/list/restore — bulk re-insert items (used by undo)
func (s *Server) handleListRestore(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	var items []struct {
		Name       string `json:"name"`
		Brand      string `json:"brand"`
		Department string `json:"department"`
		Quantity   int    `json:"quantity"`
		Size       string `json:"size"`
		Notes      string `json:"notes"`
		Checked    bool   `json:"checked"`
		Urgent     bool   `json:"urgent"`
	}
	if !decodeJSON(w, r, &items) {
		return
	}

	// Cap restore size to prevent abuse
	if len(items) > 500 {
		writeBadRequest(w, "Too many items to restore.")
		return
	}

	for _, item := range items {
		if strings.TrimSpace(item.Name) == "" {
			continue
		}
		qty := item.Quantity
		if qty < 1 {
			qty = 1
		}
		dept := item.Department
		if dept == "" {
			dept = "Other"
		}
		checked := 0
		// A restored checked item is credited to the user who restored it.
		var checkedBy, checkedAt interface{}
		if item.Checked {
			checked = 1
			checkedBy = session.UserID
			checkedAt = time.Now().UTC()
		}
		urgent := 0
		if item.Urgent {
			urgent = 1
		}
		_, err := s.db.Exec(
			`INSERT INTO list_items (user_id, name, brand, department, quantity, size, notes, checked, urgent, source, checked_by, checked_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'app', ?, ?)`,
			session.UserID, strings.TrimSpace(item.Name), strings.TrimSpace(item.Brand),
			dept, qty, strings.TrimSpace(item.Size), strings.TrimSpace(item.Notes), checked, urgent, checkedBy, checkedAt,
		)
		if err != nil {
			dbError(w, err, "We couldn't restore your list. Please try again.")
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}

// =============================================================================
// SSE — Real-time list synchronization
// =============================================================================

// broadcastListUpdate sends an SSE event to all connected clients in the given
// household (or to all clients of a specific user if householdID is 0).
// This is fire-and-forget — slow or disconnected clients are skipped.
func (s *Server) broadcastListUpdate(householdID int64, userID string) {
	msg := []byte("event: list-update\ndata: {}\n\n")
	s.sseClients.Range(func(key, _ any) bool {
		client := key.(*sseClient)
		// Match by household if the user is in one, otherwise match by user ID
		if householdID > 0 && client.householdID == householdID {
			select {
			case client.ch <- msg:
			default:
				// Channel full — skip this client (it will catch up on next event)
			}
		} else if householdID == 0 && client.userID == userID {
			select {
			case client.ch <- msg:
			default:
			}
		}
		return true
	})
}

// hasSSEClient reports whether userID has at least one live stream registered.
// broadcastCommandResult reaches only those streams, so a command may be
// answered "202 processing" only while this is true; with no stream the reply
// would be dropped and the user would never see it.
func (s *Server) hasSSEClient(userID string) bool {
	found := false
	s.sseClients.Range(func(key, _ any) bool {
		if key.(*sseClient).userID == userID {
			found = true
			return false
		}
		return true
	})
	return found
}

// broadcastCommandResult sends a command-result SSE event to a specific user.
// Used for async command processing — the result of a slow Claude parse is pushed
// to the client after the HTTP response has already been sent.
func (s *Server) broadcastCommandResult(userID string, result interface{}) {
	data, err := json.Marshal(result)
	if err != nil {
		log.Printf("[sse] failed to marshal command result: %v", err)
		return
	}
	msg := []byte("event: command-result\ndata: " + string(data) + "\n\n")
	s.sseClients.Range(func(key, _ any) bool {
		client := key.(*sseClient)
		if client.userID == userID {
			select {
			case client.ch <- msg:
			default:
			}
		}
		return true
	})
}

// handleListStream handles GET /api/list/stream — SSE endpoint for real-time list updates.
func (s *Server) handleListStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	// Check that the ResponseWriter supports flushing (required for SSE)
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Streaming not supported"})
		return
	}

	householdID := getUserHouseholdID(s.db, session.UserID)

	// Set SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // Disable nginx buffering if behind proxy
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// Register this client
	client := &sseClient{
		householdID: householdID,
		userID:      session.UserID,
		ch:          make(chan []byte, 8),
	}
	s.sseClients.Store(client, struct{}{})
	defer s.sseClients.Delete(client)

	log.Printf("[sse] client connected: user=%s household=%d", session.UserID, householdID)

	// Use request context to detect client disconnection
	ctx := r.Context()

	// Heartbeat ticker — keeps the connection alive (30s)
	heartbeat := time.NewTicker(30 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Printf("[sse] client disconnected: user=%s", session.UserID)
			return
		case msg := <-client.ch:
			_, err := w.Write(msg)
			if err != nil {
				log.Printf("[sse] write error for user=%s: %v", session.UserID, err)
				return
			}
			flusher.Flush()
		case <-heartbeat.C:
			_, err := w.Write([]byte(": heartbeat\n\n"))
			if err != nil {
				log.Printf("[sse] heartbeat error for user=%s: %v", session.UserID, err)
				return
			}
			flusher.Flush()
		}
	}
}

// =============================================================================

func (s *Server) handleBrandResolve(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	// Per-user rate limit: 60 brand picks per hour (shares the parse limiter
	// map under its own key).
	if checkRateLimitBucket(&s.parseLimiter, "brand-resolve:"+session.UserID, time.Hour, 60) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many requests — please wait a few minutes"})
		return
	}

	var req BrandResolveRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	if req.ItemID == 0 || req.Brand == "" {
		writeBadRequest(w, "item_id and brand are required")
		return
	}

	// Update the item's brand — scoped to household ownership
	whereClause, whereArgs := householdItemsWhereClause(s.db, session.UserID)
	updateArgs := append([]interface{}{req.Brand, req.ItemID}, whereArgs...)
	result, err := s.db.Exec("UPDATE list_items SET brand = ? WHERE id = ? AND "+whereClause, updateArgs...)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update item"})
		return
	}
	if rows, _ := result.RowsAffected(); rows == 0 {
		writeNotFound(w, "Item not found")
		return
	}

	// Record the brand choice for preference learning
	category := req.ProductCategory
	if category == "" {
		var itemName string
		s.db.QueryRow("SELECT name FROM list_items WHERE id = ?", req.ItemID).Scan(&itemName)
		category = itemName
	}
	recordBrandChoice(s.db, session.UserID, category, req.Brand, "disambiguation")
	recordModification(s.db, req.ItemID, session.UserID, "updated", "brand resolved to "+req.Brand, "app")
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)

	// Return the updated item
	item, err := getItemByID(s.db, req.ItemID, session.UserID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to load item"})
		return
	}

	writeJSON(w, http.StatusOK, item)
}

const (
	// shareLinksPerUserPerDay caps POST /api/list/share per user per
	// inviteLinkWindow.
	shareLinksPerUserPerDay = 30
)

// handleShareList handles POST /api/list/share — creates a shared link for the user's list.
func (s *Server) handleShareList(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	if checkRateLimitBucket(&s.inviteLimiter, "share:"+session.UserID, inviteLinkWindow, shareLinksPerUserPerDay) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": "You've shared a lot of links today. Try again tomorrow.",
		})
		return
	}

	// Generate 16-byte hex code
	codeBytes := make([]byte, 16)
	if _, err := rand.Read(codeBytes); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to generate share code"})
		return
	}
	code := hex.EncodeToString(codeBytes)

	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to create share link")
		return
	}
	defer tx.Rollback()

	// Lock the sharer's row so concurrent shares by one user run one at a
	// time, each copying the list as it stands.
	var lockedID string
	if err := tx.QueryRow("SELECT id FROM users WHERE id = ? FOR UPDATE", session.UserID).Scan(&lockedID); err != nil {
		dbError(w, err, "Failed to create share link")
		return
	}
	if refuseDeletedAccount(w, tx, session.UserID) {
		return
	}

	// The link is read-only: it never carries a household invite. Joining a
	// household goes only through an explicit invite (POST /api/settings/invite).
	// It shows a frozen copy of the list as it is now, so later edits and a
	// later move to another household never reach it.
	shareHID := getUserHouseholdID(tx, session.UserID)
	snapshot, err := sharedListSnapshot(tx, session.UserID)
	if err != nil {
		dbError(w, err, "Failed to create share link")
		return
	}

	// Insert shared link with 7-day expiry
	expiresAt := time.Now().Add(7 * 24 * time.Hour)
	if _, err := tx.Exec(
		"INSERT INTO shared_links (code, user_id, household_id, invite_code, expires_at, snapshot_json) VALUES (?, ?, ?, '', ?, ?)",
		code, session.UserID, shareHID, expiresAt, snapshot,
	); err != nil {
		dbError(w, err, "Failed to create share link")
		return
	}
	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to create share link")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"url":        "/shared/" + code,
		"code":       code,
		"expires_at": expiresAt.Format(time.RFC3339),
	})
}

// handleSharedView handles requests under /api/shared/{code}:
//
//	GET  /api/shared/{code}             → view shared list or saved list (no auth required)
//	POST /api/shared/{code}/copy        → copy a shared saved list (auth required)
//	POST /api/shared/{code}/add-to-list → merge shared saved list into active list (auth required)
func (s *Server) handleSharedView(w http.ResponseWriter, r *http.Request) {
	// Extract code and optional action from URL path
	tail := strings.TrimPrefix(r.URL.Path, "/api/shared/")
	if tail == "" {
		writeBadRequest(w, "Missing share code")
		return
	}

	parts := strings.SplitN(tail, "/", 2)
	code := parts[0]
	action := ""
	if len(parts) == 2 {
		action = parts[1]
	}

	// Look up the shared link
	var userID string
	var snapshot sql.NullString
	var householdID, savedListID sql.NullInt64
	var expiresAt string
	err := s.db.QueryRow(
		"SELECT user_id, household_id, snapshot_json, expires_at, saved_list_id FROM shared_links WHERE code = ?",
		code,
	).Scan(&userID, &householdID, &snapshot, &expiresAt, &savedListID)
	if err != nil {
		writeNotFound(w, "Share link not found")
		return
	}

	// Check expiry
	expiry, err := parseDBTime(expiresAt)
	if err != nil || time.Now().After(expiry) {
		writeJSON(w, http.StatusGone, map[string]string{"error": "This share link has expired"})
		return
	}

	// Handle saved list actions (copy / add-to-list)
	if action != "" {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
			return
		}
		if !savedListID.Valid {
			writeBadRequest(w, "This share link is not for a saved list")
			return
		}
		switch action {
		case "copy":
			s.handleSharedSavedListCopy(w, r, int(savedListID.Int64), userID)
		case "add-to-list":
			s.handleSharedSavedListAddToList(w, r, int(savedListID.Int64))
		default:
			writeNotFound(w, "Not found")
		}
		return
	}

	// GET only for viewing
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}

	if !savedListID.Valid {
		w.Header().Set("Cache-Control", "no-store")
		// A list link shows only the frozen copy made at share time. A link
		// made before copies existed has none, and shows nothing.
		if !snapshot.Valid {
			writeJSON(w, http.StatusGone, map[string]string{"error": "This share link has expired"})
			return
		}
		// The copy holds housemates' items too, so it ends when the sharer
		// leaves the household it was shared from.
		if householdID.Valid && householdID.Int64 != 0 && householdID.Int64 != getUserHouseholdID(s.db, userID) {
			writeJSON(w, http.StatusGone, map[string]string{"error": "This share link has expired"})
			return
		}
	}

	// Increment view count
	s.db.Exec("UPDATE shared_links SET view_count = view_count + 1 WHERE code = ?", code)

	// Get sharer's name
	var sharerName string
	s.db.QueryRow("SELECT COALESCE(name, '') FROM users WHERE id = ?", userID).Scan(&sharerName)

	// Saved list share: return saved list items
	if savedListID.Valid {
		slID := int(savedListID.Int64)
		var listName, storeName string
		s.db.QueryRow("SELECT COALESCE(name,''), COALESCE(store_name,'') FROM saved_lists WHERE id = ?", slID).Scan(&listName, &storeName)

		items, err := getSavedListItems(s.db, slID)
		if err != nil {
			dbError(w, err, "Failed to load shared list")
			return
		}

		resp := map[string]interface{}{
			"type":          "saved_list",
			"items":         items,
			"sharer_name":   sharerName,
			"list_name":     listName,
			"saved_list_id": slID,
			"expires_at":    expiry.Format(time.RFC3339),
		}
		if storeName != "" {
			resp["store_name"] = storeName
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}

	// Active list share: the frozen copy made at share time.
	var snap sharedSnapshot
	if err := json.Unmarshal([]byte(snapshot.String), &snap); err != nil {
		writeJSON(w, http.StatusGone, map[string]string{"error": "This share link has expired"})
		return
	}
	if snap.Items == nil {
		snap.Items = []sharedItem{}
	}
	// Never an invite: joining a household is only through an explicit invite.
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"items":       snap.Items,
		"sharer_name": snap.SharerName,
		"expires_at":  expiry.Format(time.RFC3339),
	})
}

// sharedItem is one row of a list share's frozen copy.
type sharedItem struct {
	Name       string `json:"name"`
	Brand      string `json:"brand,omitempty"`
	Department string `json:"department,omitempty"`
	Quantity   int    `json:"quantity"`
	Checked    bool   `json:"checked"`
}

// sharedSnapshot is the frozen copy a list share stores in
// shared_links.snapshot_json.
type sharedSnapshot struct {
	SharerName string       `json:"sharer_name"`
	Items      []sharedItem `json:"items"`
}

// sharedListSnapshot copies the items userID sees on the household list now,
// and the sharer's name, as the JSON a list share stores.
func sharedListSnapshot(q dbExecer, userID string) (string, error) {
	snap := sharedSnapshot{Items: []sharedItem{}}
	if err := q.QueryRow("SELECT COALESCE(name, '') FROM users WHERE id = ?", userID).Scan(&snap.SharerName); err != nil {
		return "", err
	}
	whereClause, whereArgs := liveHouseholdItemsSQL("user_id", userID)
	rows, err := q.Query(
		"SELECT name, COALESCE(brand, ''), COALESCE(department, ''), COALESCE(quantity, 1), checked FROM list_items WHERE "+whereClause+" ORDER BY name",
		whereArgs...,
	)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var item sharedItem
		if err := rows.Scan(&item.Name, &item.Brand, &item.Department, &item.Quantity, &item.Checked); err != nil {
			return "", err
		}
		snap.Items = append(snap.Items, item)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	b, err := json.Marshal(snap)
	return string(b), err
}

// =============================================================================

// clearResult is POST /api/list/clear's body: success, plus the trip saved
// before the clear when there is one, which the receipt flow sends back.
func clearResult(tripID int) map[string]interface{} {
	out := map[string]interface{}{"success": true}
	if tripID > 0 {
		out["trip_id"] = tripID
	}
	return out
}
