package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

func (s *Server) requireSession(w http.ResponseWriter, r *http.Request) (Session, bool) {
	// Cookie path first — a usable cookie always wins and costs nothing extra.
	staleCookie := false
	if cookie, err := r.Cookie("session"); err == nil {
		if session, ok := s.sessions.GetSession(cookie.Value); ok {
			return session, true
		}
		log.Printf("[auth] invalid/expired session on %s %s", r.Method, r.URL.Path)
		staleCookie = true
	} else {
		log.Printf("[auth] no session cookie on %s %s: %v", r.Method, r.URL.Path, err)
	}

	// No usable cookie: try an Authorization: Bearer Clerk session JWT. With
	// CLERK_ENABLED unset this is one env read and nothing else, so the dark
	// build is identical to today's.
	clerkSession, err := VerifyClerkRequest(r, s.resolveClerkSession)
	if err != nil {
		dbError(w, err, "Failed to verify sign-in")
		return Session{}, false
	}
	if clerkSession != nil {
		return *clerkSession, true
	}

	// Same two messages, same conditions, as before this change.
	msg := "Not logged in"
	if staleCookie {
		msg = "Session expired"
	}
	writeJSON(w, http.StatusUnauthorized, map[string]string{"error": msg})
	return Session{}, false
}

// isAdmin reports whether the session belongs to an owner. Server-side only:
// the user's Clerk id must be in the ADMIN_CLERK_USER_IDS allowlist.
func (s *Server) isAdmin(session Session) bool {
	if len(s.config.AdminClerkUserIDs) == 0 || session.UserID == "" {
		return false
	}
	var clerkID sql.NullString
	if err := s.db.QueryRow("SELECT clerk_user_id FROM users WHERE id = ?", session.UserID).Scan(&clerkID); err != nil || !clerkID.Valid || clerkID.String == "" {
		return false
	}
	for _, id := range s.config.AdminClerkUserIDs {
		if id == clerkID.String {
			return true
		}
	}
	return false
}

// requireAdmin checks for a valid session that isAdmin accepts.
// Returns the session and true if authorized, or writes an error and returns false.
func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) (Session, bool) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return Session{}, false
	}
	if !s.isAdmin(session) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden"})
		return Session{}, false
	}
	return session, true
}

// handleAdminDashboard handles GET /api/admin/dashboard?days=30
func (s *Server) handleAdminDashboard(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}

	days := 30
	if d := r.URL.Query().Get("days"); d != "" {
		if parsed, err := strconv.Atoi(d); err == nil && parsed > 0 && parsed <= 365 {
			days = parsed
		}
	}

	modifier := fmt.Sprintf("-%d days", days)

	// Use reporting DB if available to avoid hitting production
	db := s.adminDB()

	var activeUsers, totalUsers, newUsers int
	if err := db.QueryRow("SELECT COUNT(DISTINCT id) FROM users WHERE last_active >= datetime('now', ?)", modifier).Scan(&activeUsers); err != nil {
		log.Printf("[admin] failed to count active users: %v", err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM users").Scan(&totalUsers); err != nil {
		log.Printf("[admin] failed to count total users: %v", err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM users WHERE created_at >= datetime('now', ?)", modifier).Scan(&newUsers); err != nil {
		log.Printf("[admin] failed to count new users: %v", err)
	}

	var referralsInPeriod int
	if err := db.QueryRow("SELECT COUNT(*) FROM referrals WHERE created_at >= datetime('now', ?)", modifier).Scan(&referralsInPeriod); err != nil {
		log.Printf("[admin] failed to count referrals: %v", err)
	}

	var kFactor float64
	if newUsers > 0 {
		kFactor = float64(referralsInPeriod) / float64(newUsers)
	}

	type leaderEntry struct {
		Name      string `json:"name"`
		Points    int    `json:"points"`
		Referrals int    `json:"referrals"`
	}

	rows, err := db.Query(`
		SELECT COALESCE(u.name,''), COALESCE(u.referral_points,0), COUNT(r.id) as ref_count
		FROM users u
		JOIN referrals r ON r.referrer_id = u.id
		GROUP BY u.id
		ORDER BY COALESCE(u.referral_points,0) DESC
		LIMIT 20
	`)
	var leaderboard []leaderEntry
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var e leaderEntry
			if err := rows.Scan(&e.Name, &e.Points, &e.Referrals); err == nil {
				leaderboard = append(leaderboard, e)
			}
		}
		if err := rows.Err(); err != nil {
			log.Printf("[admin] leaderboard row iteration error: %v", err)
		}
	}
	if leaderboard == nil {
		leaderboard = []leaderEntry{}
	}

	// NPS data
	type npsEntry struct {
		Score     int    `json:"score"`
		Comment   string `json:"comment"`
		UserName  string `json:"user_name"`
		CreatedAt string `json:"created_at"`
	}

	var npsScore float64
	var npsTotal, npsPromoters, npsDetractors int
	npsRow := db.QueryRow(`
		SELECT COUNT(*),
			COALESCE(SUM(CASE WHEN score >= 9 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN score <= 6 THEN 1 ELSE 0 END), 0)
		FROM nps_responses WHERE created_at >= datetime('now', ?)`, modifier)
	if err := npsRow.Scan(&npsTotal, &npsPromoters, &npsDetractors); err != nil {
		log.Printf("[admin] failed to calculate NPS: %v", err)
	}
	if npsTotal > 0 {
		npsScore = (float64(npsPromoters) - float64(npsDetractors)) / float64(npsTotal) * 100
	}

	npsRows, err := db.Query(`
		SELECT n.score, n.comment, COALESCE(u.name,''), n.created_at
		FROM nps_responses n
		JOIN users u ON u.id = n.user_id
		WHERE n.created_at >= datetime('now', ?)
		ORDER BY n.created_at DESC
		LIMIT 100
	`, modifier)
	var npsResponses []npsEntry
	if err == nil {
		defer npsRows.Close()
		for npsRows.Next() {
			var e npsEntry
			if err := npsRows.Scan(&e.Score, &e.Comment, &e.UserName, &e.CreatedAt); err == nil {
				npsResponses = append(npsResponses, e)
			}
		}
		if err := npsRows.Err(); err != nil {
			log.Printf("[admin] NPS row iteration error: %v", err)
		}
	}
	if npsResponses == nil {
		npsResponses = []npsEntry{}
	}

	// Swap deal stats — single query
	var swapOffered, swapAccepted, swapDeclined int
	db.QueryRow(`
		SELECT COALESCE(SUM(CASE WHEN action='offered' THEN 1 END), 0),
		       COALESCE(SUM(CASE WHEN action='accepted' THEN 1 END), 0),
		       COALESCE(SUM(CASE WHEN action='declined' THEN 1 END), 0)
		FROM swap_events WHERE created_at >= datetime('now', ?)`, modifier).Scan(&swapOffered, &swapAccepted, &swapDeclined)
	var swapAcceptRate float64
	if swapOffered > 0 {
		swapAcceptRate = float64(swapAccepted) / float64(swapOffered) * 100
	}

	// Rebate ledger stats
	var rebatesPendingCents, rebatesIssuedCents int
	db.QueryRow("SELECT COALESCE(SUM(amount_cents),0) FROM swap_rebates WHERE status = 'pending'").Scan(&rebatesPendingCents)
	db.QueryRow("SELECT COALESCE(SUM(amount_cents),0) FROM swap_rebates WHERE status IN ('issued','paid')").Scan(&rebatesIssuedCents)
	var rebatesVerifiedCents, rebatesPendingPurchaseCents int
	db.QueryRow("SELECT COALESCE(SUM(amount_cents),0) FROM swap_rebates WHERE status = 'verified'").Scan(&rebatesVerifiedCents)
	db.QueryRow("SELECT COALESCE(SUM(amount_cents),0) FROM swap_rebates WHERE status = 'pending_purchase'").Scan(&rebatesPendingPurchaseCents)
	// Brand budget held by fully_free accepts awaiting a receipt (REB-10).
	var fullyFreeReservedCents int
	db.QueryRow("SELECT COALESCE(SUM(budget_reserved_cents),0) FROM brand_deals").Scan(&fullyFreeReservedCents)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"active_users":           activeUsers,
		"total_users":            totalUsers,
		"new_users":              newUsers,
		"k_factor":               kFactor,
		"leaderboard":            leaderboard,
		"days":                   days,
		"nps_responses":          npsResponses,
		"nps_score":              npsScore,
		"nps_total":              npsTotal,
		"nps_promoters":          npsPromoters,
		"nps_detractors":         npsDetractors,
		"swap_offered":           swapOffered,
		"swap_accepted":          swapAccepted,
		"swap_declined":          swapDeclined,
		"swap_accept_rate":       swapAcceptRate,
		"rebates_pending_cents":  rebatesPendingCents,
		"rebates_issued_cents":   rebatesIssuedCents,

		// Liability not yet payable: verified (in the hold) and awaiting purchase.
		"rebates_verified_cents":         rebatesVerifiedCents,
		"rebates_pending_purchase_cents": rebatesPendingPurchaseCents,
		"fully_free_reserved_cents":      fullyFreeReservedCents,
	})
}

// handleAdminAnalytics handles GET /api/admin/analytics?days=30
// Returns anonymized/aggregated item event data from item_modifications.
func (s *Server) handleAdminAnalytics(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}

	days := 30
	if d := r.URL.Query().Get("days"); d != "" {
		if parsed, err := strconv.Atoi(d); err == nil && parsed > 0 && parsed <= 365 {
			days = parsed
		}
	}
	modifier := fmt.Sprintf("-%d days", days)

	// Use reporting DB if available
	db := s.adminDB()

	// 1. Items created
	var itemsCreated int
	db.QueryRow("SELECT COUNT(*) FROM item_modifications WHERE action = 'added' AND created_at >= datetime('now', ?)", modifier).Scan(&itemsCreated)

	// 2. Items by source (only 'added' actions)
	itemsBySource := map[string]int{}
	srcRows, err := db.Query("SELECT COALESCE(source,'unknown'), COUNT(*) FROM item_modifications WHERE action = 'added' AND created_at >= datetime('now', ?) GROUP BY COALESCE(source,'unknown')", modifier)
	if err == nil {
		defer srcRows.Close()
		for srcRows.Next() {
			var src string
			var cnt int
			if srcRows.Scan(&src, &cnt) == nil {
				itemsBySource[src] = cnt
			}
		}
	}

	// 3. Items by department (only 'added' actions)
	itemsByDept := map[string]int{}
	deptRows, err := db.Query(`
		SELECT COALESCE(li.department,'Other'), COUNT(*)
		FROM item_modifications im
		JOIN list_items li ON li.id = im.item_id
		WHERE im.action = 'added' AND im.created_at >= datetime('now', ?)
		GROUP BY COALESCE(li.department,'Other')
		ORDER BY COUNT(*) DESC
	`, modifier)
	if err == nil {
		defer deptRows.Close()
		for deptRows.Next() {
			var dept string
			var cnt int
			if deptRows.Scan(&dept, &cnt) == nil {
				itemsByDept[dept] = cnt
			}
		}
	}

	// 4. Events by action (all actions)
	eventsByAction := map[string]int{}
	actRows, err := db.Query("SELECT action, COUNT(*) FROM item_modifications WHERE created_at >= datetime('now', ?) GROUP BY action", modifier)
	if err == nil {
		defer actRows.Close()
		for actRows.Next() {
			var action string
			var cnt int
			if actRows.Scan(&action, &cnt) == nil {
				eventsByAction[action] = cnt
			}
		}
	}

	// 5. Events by day (all actions)
	type dayCount struct {
		Date  string `json:"date"`
		Count int    `json:"count"`
	}
	var eventsByDay []dayCount
	dayRows, err := db.Query("SELECT date(created_at), COUNT(*) FROM item_modifications WHERE created_at >= datetime('now', ?) GROUP BY date(created_at) ORDER BY date(created_at)", modifier)
	if err == nil {
		defer dayRows.Close()
		for dayRows.Next() {
			var dc dayCount
			if dayRows.Scan(&dc.Date, &dc.Count) == nil {
				eventsByDay = append(eventsByDay, dc)
			}
		}
	}
	if eventsByDay == nil {
		eventsByDay = []dayCount{}
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"days":              days,
		"items_created":     itemsCreated,
		"items_by_source":   itemsBySource,
		"items_by_department": itemsByDept,
		"events_by_action":  eventsByAction,
		"events_by_day":     eventsByDay,
	})
}

// handleAdminDeals handles GET/POST/PUT/DELETE /api/admin/deals
func (s *Server) handleAdminDeals(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}

	switch r.Method {
	case http.MethodGet:
		rows, err := s.db.Query(`
			SELECT id, competitor_product, offer_brand, offer_product, discount_cents,
			       total_budget_cents, budget_spent_cents, budget_reserved_cents, status,
			       starts_at, COALESCE(ends_at,''), created_at,
			       offer_price_cents, competitor_price_cents,
			       offer_size, competitor_size,
			       offer_unit_price, competitor_unit_price,
			       unit_label, why_bullets, allergen_notes,
			       deal_type, quantity_offered, trial_product_name, trial_size, campaign_tag,
			       COALESCE(review_status,''), COALESCE(review_note,''),
			       COALESCE(reviewed_by,''), COALESCE(reviewed_at,''), COALESCE(submitted_at,'')
			FROM brand_deals WHERE status != 'deleted'
			ORDER BY CASE WHEN status = 'pending_review' THEN 0 ELSE 1 END, created_at DESC
		`)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to load deals"})
			return
		}
		defer rows.Close()

		var deals []BrandDeal
		for rows.Next() {
			var d BrandDeal
			if err := rows.Scan(&d.ID, &d.CompetitorProduct, &d.OfferBrand, &d.OfferProduct,
				&d.DiscountCents, &d.TotalBudgetCents, &d.BudgetSpentCents, &d.BudgetReservedCents, &d.Status,
				&d.StartsAt, &d.EndsAt, &d.CreatedAt,
				&d.OfferPriceCents, &d.CompetitorPriceCents,
				&d.OfferSize, &d.CompetitorSize,
				&d.OfferUnitPrice, &d.CompetitorUnitPrice,
				&d.UnitLabel, &d.WhyBullets, &d.AllergenNotes,
				&d.DealType, &d.QuantityOffered, &d.TrialProductName, &d.TrialSize, &d.CampaignTag,
				&d.ReviewStatus, &d.ReviewNote, &d.ReviewedBy, &d.ReviewedAt, &d.SubmittedAt); err != nil {
				log.Printf("[admin-deals] scan error: %v", err)
				continue
			}
			deals = append(deals, d)
		}
		if deals == nil {
			deals = []BrandDeal{}
		}
		writeJSON(w, http.StatusOK, deals)

	case http.MethodPost:
		var deal BrandDeal
		if err := json.NewDecoder(r.Body).Decode(&deal); err != nil {
			writeBadRequest(w, "Invalid request body")
			return
		}
		deal.CompetitorProduct = strings.TrimSpace(deal.CompetitorProduct)
		deal.OfferBrand = strings.TrimSpace(deal.OfferBrand)
		deal.OfferProduct = strings.TrimSpace(deal.OfferProduct)
		if deal.CompetitorProduct == "" || deal.OfferBrand == "" || deal.OfferProduct == "" {
			writeBadRequest(w, "competitor_product, offer_brand, and offer_product are required")
			return
		}
		if deal.DiscountCents < 0 || deal.TotalBudgetCents < 0 || deal.OfferPriceCents < 0 || deal.CompetitorPriceCents < 0 {
			writeBadRequest(w, "Price and budget values must not be negative")
			return
		}
		if deal.Status == "" {
			deal.Status = "active"
		}
		if deal.DealType == "" {
			deal.DealType = "sku_swap"
		}
		if deal.QuantityOffered == 0 {
			deal.QuantityOffered = 1
		}

		result, err := s.db.Exec(`
			INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents,
			                         total_budget_cents, status, ends_at,
			                         offer_price_cents, competitor_price_cents,
			                         offer_size, competitor_size,
			                         offer_unit_price, competitor_unit_price,
			                         unit_label, why_bullets, allergen_notes,
			                         deal_type, quantity_offered, trial_product_name, trial_size, campaign_tag)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			deal.CompetitorProduct, deal.OfferBrand, deal.OfferProduct, deal.DiscountCents,
			deal.TotalBudgetCents, deal.Status, nullIfEmpty(deal.EndsAt),
			deal.OfferPriceCents, deal.CompetitorPriceCents,
			deal.OfferSize, deal.CompetitorSize,
			deal.OfferUnitPrice, deal.CompetitorUnitPrice,
			deal.UnitLabel, jsonArrayText(deal.WhyBullets), deal.AllergenNotes,
			deal.DealType, deal.QuantityOffered, deal.TrialProductName, deal.TrialSize, deal.CampaignTag,
		)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to create deal"})
			return
		}
		id, _ := result.LastInsertId()
		deal.ID = int(id)
		writeJSON(w, http.StatusCreated, deal)

	case http.MethodPut:
		var deal BrandDeal
		if err := json.NewDecoder(r.Body).Decode(&deal); err != nil {
			writeBadRequest(w, "Invalid request body")
			return
		}
		if deal.ID == 0 {
			writeBadRequest(w, "id is required")
			return
		}
		// A negative discount or budget would credit the brand at accept.
		if deal.DiscountCents < 0 || deal.TotalBudgetCents < 0 || deal.OfferPriceCents < 0 || deal.CompetitorPriceCents < 0 {
			writeBadRequest(w, "Price and budget values must not be negative")
			return
		}
		// The budget is never cut below what the deal has spent plus what it
		// holds for swaps awaiting a receipt (decision 9), decided in the
		// UPDATE's WHERE. 0 (unlimited) and an unchanged budget are always
		// allowed, so Pause and other edits work on a legacy row. A refusal re-reads
		// the amounts; if they moved so the budget now fits, it tries again.
		for attempt := 0; ; attempt++ {
			res, err := s.db.Exec(`
			UPDATE brand_deals SET competitor_product = ?, offer_brand = ?, offer_product = ?,
			       discount_cents = ?, total_budget_cents = ?, status = ?, ends_at = ?,
			       offer_price_cents = ?, competitor_price_cents = ?,
			       offer_size = ?, competitor_size = ?,
			       offer_unit_price = ?, competitor_unit_price = ?,
			       unit_label = ?, why_bullets = ?, allergen_notes = ?,
			       deal_type = ?, quantity_offered = ?, trial_product_name = ?, trial_size = ?, campaign_tag = ?
			WHERE id = ? AND `+budgetFloorSQL+` AND (deal_type = ? OR NOT `+dealHoldsMoneySQL+`)`,
				deal.CompetitorProduct, deal.OfferBrand, deal.OfferProduct,
				deal.DiscountCents, deal.TotalBudgetCents, deal.Status, nullIfEmpty(deal.EndsAt),
				deal.OfferPriceCents, deal.CompetitorPriceCents,
				deal.OfferSize, deal.CompetitorSize,
				deal.OfferUnitPrice, deal.CompetitorUnitPrice,
				deal.UnitLabel, jsonArrayText(deal.WhyBullets), deal.AllergenNotes,
				deal.DealType, deal.QuantityOffered, deal.TrialProductName, deal.TrialSize, deal.CampaignTag,
				deal.ID, deal.TotalBudgetCents, deal.TotalBudgetCents, deal.TotalBudgetCents, deal.DealType,
			)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update deal"})
				return
			}
			if n, _ := res.RowsAffected(); n > 0 {
				break
			}
			var current, spent, reserved int
			var currentType string
			var holds bool
			if err := s.db.QueryRow("SELECT total_budget_cents, budget_spent_cents, budget_reserved_cents, deal_type, "+dealHoldsMoneySQL+" FROM brand_deals WHERE id = ?", deal.ID).
				Scan(&current, &spent, &reserved, &currentType, &holds); err != nil {
				break // no such deal: answered as before
			}
			// Release review #2: a type change while swaps hold money would
			// let one kind of accept spend what the other kind holds.
			if deal.DealType != currentType && holds {
				writeConflict(w, "Deal type cannot change while swaps are waiting for a receipt.")
				return
			}
			if budgetBelowCommitted(deal.TotalBudgetCents, current, spent, reserved) || attempt >= 2 {
				writeBadRequest(w, msgBudgetBelowCommitted(spent, reserved))
				return
			}
		}
		writeJSON(w, http.StatusOK, deal)

	case http.MethodDelete:
		var req struct {
			ID int `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == 0 {
			writeBadRequest(w, "id is required")
			return
		}
		// Soft-delete: set status='deleted' instead of hard DELETE to preserve
		// FK references from swap_events and swap_rebates (B12 fix)
		result, err := s.db.Exec("UPDATE brand_deals SET status = 'deleted' WHERE id = ?", req.ID)
		if err != nil {
			log.Printf("[admin] failed to soft-delete deal %d: %v", req.ID, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to delete deal"})
			return
		}
		rows, _ := result.RowsAffected()
		if rows == 0 {
			writeNotFound(w, "Deal not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
	}
}

// handleAdminDealReview handles POST /api/admin/deals/{id}/review
// Allows admins to approve or reject brand campaigns before they go live.
func (s *Server) handleAdminDealReview(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	admin, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}

	// Extract deal ID from path: /api/admin/deals/{id}/review
	path := strings.TrimPrefix(r.URL.Path, "/api/admin/deals/")
	path = strings.TrimSuffix(path, "/review")
	dealID, err := strconv.Atoi(path)
	if err != nil || dealID == 0 {
		writeBadRequest(w, "Invalid deal ID")
		return
	}

	var req struct {
		Action string `json:"action"` // "approve" or "reject"
		Note   string `json:"note"`   // optional review note
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	if req.Action != "approve" && req.Action != "reject" {
		writeBadRequest(w, "action must be 'approve' or 'reject'")
		return
	}

	// Verify the deal exists and is pending review
	var currentStatus, currentReviewStatus string
	err = s.db.QueryRow("SELECT status, COALESCE(review_status,'') FROM brand_deals WHERE id = ?", dealID).Scan(&currentStatus, &currentReviewStatus)
	if err != nil {
		writeNotFound(w, "Deal not found")
		return
	}
	if currentStatus != "pending_review" {
		writeBadRequest(w, fmt.Sprintf("Deal is not pending review (current status: %s)", currentStatus))
		return
	}

	// Get admin identifier for audit trail
	adminIdentifier := fmt.Sprintf("user_%s", admin.UserID)

	if req.Action == "approve" {
		_, err = s.db.Exec(`UPDATE brand_deals SET status = 'active', review_status = 'approved', review_note = ?, reviewed_by = ?, reviewed_at = CURRENT_TIMESTAMP WHERE id = ?`,
			req.Note, adminIdentifier, dealID)
		if err != nil {
			dbError(w, err, "Failed to approve deal")
			return
		}
		log.Printf("[admin] deal %d approved by %s", dealID, adminIdentifier)
		writeJSON(w, http.StatusOK, map[string]string{"message": "Deal approved and now live", "status": "active"})
	} else {
		_, err = s.db.Exec(`UPDATE brand_deals SET status = 'rejected', review_status = 'rejected', review_note = ?, reviewed_by = ?, reviewed_at = CURRENT_TIMESTAMP WHERE id = ?`,
			req.Note, adminIdentifier, dealID)
		if err != nil {
			dbError(w, err, "Failed to reject deal")
			return
		}
		log.Printf("[admin] deal %d rejected by %s: %s", dealID, adminIdentifier, req.Note)
		writeJSON(w, http.StatusOK, map[string]string{"message": "Deal rejected", "status": "rejected"})
	}
}

// rebateHoldDays is how long a verified fully_free rebate is held before it
// becomes payable.
const rebateHoldDays = 30

// payableRebateSQL selects swap_rebates (alias sr) that are owed now:
// 'pending' with a verified receipt claim for the same swap event and user
// whose payout hold has passed, or 'verified' (fully_free) with the hold
// elapsed. Its one placeholder takes rebateHoldCutoff().
const payableRebateSQL = `(((sr.status = 'pending' AND EXISTS (SELECT 1 FROM swap_claims sc
	WHERE sc.swap_event_id = sr.swap_event_id AND sc.user_id = sr.user_id AND sc.status = 'verified'
	AND sc.payout_held_until IS NOT NULL AND sc.payout_held_until <= NOW()))
	OR (sr.status = 'verified' AND sr.verified_at IS NOT NULL AND sr.verified_at <= ?))
	AND (NOT EXISTS (SELECT 1 FROM brand_transactions bh WHERE bh.swap_event_id = sr.swap_event_id AND bh.type = 'rebate_hold')
	     OR EXISTS (SELECT 1 FROM brand_transactions bp WHERE bp.swap_event_id = sr.swap_event_id AND bp.type = 'rebate_paid'
	                AND bp.funded_at IS NOT NULL)))`
// The last clause: a rebate whose acceptance holds brand money is payable only
// once the brand has paid it from collected deposits (a funded rebate_paid
// ledger row). Groflo never fronts brand money: while the brand owes, the
// rebate stays coming, and it becomes payable when a deposit covers it.

// rebateHoldCutoff returns the latest verified_at that is past the hold, in
// the format handleFullyFreeVerify writes.
func rebateHoldCutoff() string {
	return time.Now().UTC().Add(-rebateHoldDays * 24 * time.Hour).Format("2006-01-02 15:04:05")
}

// adminPayoutLimiter caps payout POSTs per admin. Keyed by server and admin
// user so separate Server instances never share a bucket.
var adminPayoutLimiter sync.Map

type adminPayoutKey struct {
	srv     *Server
	adminID string
}

const (
	adminPayoutWindow = 10 * time.Minute
	adminPayoutMax    = 60
	// maxPayoutRebateIDs caps rebate_ids in one payout POST.
	maxPayoutRebateIDs = 500
)

// errPayoutChanged is the 409 answer when the payable rebates no longer match
// what the admin saw.
const errPayoutChanged = "Payout list changed. Reload and try again."

// handleAdminPayouts handles GET/POST /api/admin/payouts
// GET: returns users with payable swap rebates, their contact info, the
// amounts due and the ids of the rebates that make up each amount.
// POST: marks a user's payable rebates as issued. With rebate_ids it issues
// exactly those (all must be the user's and payable, and their sum must equal
// expected_total_cents when given), else 409; without them it issues every
// payable rebate of the user. Each issued row records issued_at and issued_by.
func (s *Server) handleAdminPayouts(w http.ResponseWriter, r *http.Request) {
	admin, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}

	switch r.Method {
	case http.MethodGet:
		// One statement, so the totals and the ids come from one snapshot.
		rows, err := s.db.Query(`
			SELECT u.id, COALESCE(u.name,''), COALESCE(u.email,''),
			       SUM(sr.amount_cents) as total_cents, COUNT(sr.id) as swap_count,
			       MIN(sr.created_at) as oldest,
			       STRING_AGG(CAST(sr.id AS TEXT), ',' ORDER BY sr.id) as rebate_ids
			FROM swap_rebates sr
			JOIN users u ON u.id = sr.user_id
			WHERE `+payableRebateSQL+`
			GROUP BY u.id
			ORDER BY total_cents DESC
		`, rebateHoldCutoff())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to load payouts"})
			return
		}
		defer rows.Close()

		type payoutEntry struct {
			UserID     string  `json:"user_id"`
			Name       string  `json:"name"`
			Email      string  `json:"email"`
			TotalCents int     `json:"total_cents"`
			SwapCount  int     `json:"swap_count"`
			OldestSwap string  `json:"oldest_swap"`
			RebateIDs  []int64 `json:"rebate_ids"`
		}
		payouts := []payoutEntry{}
		for rows.Next() {
			var p payoutEntry
			var ids string
			if err := rows.Scan(&p.UserID, &p.Name, &p.Email, &p.TotalCents, &p.SwapCount, &p.OldestSwap, &ids); err != nil {
				log.Printf("[admin-payouts] scan error: %v", err)
				continue
			}
			p.RebateIDs = []int64{}
			for _, part := range strings.Split(ids, ",") {
				if id, err := strconv.ParseInt(part, 10, 64); err == nil {
					p.RebateIDs = append(p.RebateIDs, id)
				}
			}
			payouts = append(payouts, p)
		}
		writeJSON(w, http.StatusOK, payouts)

	case http.MethodPost:
		if !s.moneyGuardsOK(w) {
			return
		}
		if checkRateLimitBucket(&adminPayoutLimiter, adminPayoutKey{s, admin.UserID}, adminPayoutWindow, adminPayoutMax) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many payout requests. Try again later."})
			return
		}
		var req struct {
			UserID             string  `json:"user_id"`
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
		exact := len(req.RebateIDs) > 0

		tx, err := s.db.Begin()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update payouts"})
			return
		}
		defer tx.Rollback()

		// Lock the user's payable rows (only the listed ones, when listed) so a
		// concurrent POST waits and then finds them no longer payable.
		sel := "SELECT sr.id, sr.amount_cents FROM swap_rebates sr WHERE sr.user_id = ? AND " + payableRebateSQL
		args := []interface{}{req.UserID, rebateHoldCutoff()}
		if exact {
			sel += " AND sr.id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(req.RebateIDs)), ",") + ")"
			for _, id := range req.RebateIDs {
				args = append(args, id)
			}
		}
		sel += " ORDER BY sr.id FOR UPDATE"
		rows, err := tx.Query(sel, args...)
		if err != nil {
			log.Printf("[admin-payouts] select error: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update payouts"})
			return
		}
		var ids []interface{}
		var total int64
		for rows.Next() {
			var id, amount int64
			if err := rows.Scan(&id, &amount); err != nil {
				rows.Close()
				log.Printf("[admin-payouts] scan error: %v", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update payouts"})
				return
			}
			ids = append(ids, id)
			total += amount
		}
		rowsErr := rows.Err()
		rows.Close()
		if rowsErr != nil {
			log.Printf("[admin-payouts] rows error: %v", rowsErr)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update payouts"})
			return
		}

		if (exact && len(ids) != len(req.RebateIDs)) || (req.ExpectedTotalCents != nil && *req.ExpectedTotalCents != total) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": errPayoutChanged})
			return
		}

		var affected int64
		if len(ids) > 0 {
			// Conditional UPDATE: only rows still payable flip, so a repeat finds nothing.
			upd := "UPDATE swap_rebates sr SET status = 'issued', issued_at = NOW(), issued_by = ? WHERE sr.user_id = ? AND " +
				payableRebateSQL + " AND sr.id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + ")"
			updArgs := append([]interface{}{admin.UserID, req.UserID, rebateHoldCutoff()}, ids...)
			result, err := tx.Exec(upd, updArgs...)
			if err != nil {
				log.Printf("[admin-payouts] update error: %v", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update payouts"})
				return
			}
			affected, _ = result.RowsAffected()
			if affected != int64(len(ids)) {
				writeJSON(w, http.StatusConflict, map[string]string{"error": errPayoutChanged})
				return
			}
		}
		if err := tx.Commit(); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update payouts"})
			return
		}
		log.Printf("[admin-payouts] admin %s marked %d rebates (%d cents) as issued for user %s", admin.UserID, affected, total, req.UserID)
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "updated": affected, "total_cents": total})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
	}
}

// legalPageHTML wraps legal page content in a simple styled HTML shell.
func legalPageHTML(title, body string) string {
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>%s — Penny by Groflo</title>
<style>
*{margin:0;padding:0;box-sizing:border-box}
body{font-family:'Avenir','Avenir Next',-apple-system,'Segoe UI',sans-serif;color:#2A2A2A;background:#F7F6F3;line-height:1.6}
.wrap{max-width:640px;margin:0 auto;padding:40px 20px}
h1{font-size:24px;font-weight:700;margin-bottom:8px}
.updated{font-size:13px;color:#525252;margin-bottom:32px}
h2{font-size:18px;font-weight:600;margin:28px 0 8px}
p,ul{font-size:15px;margin-bottom:12px}
ul{padding-left:20px}
li{margin-bottom:6px}
a{color:#35644F}
.back{display:inline-block;margin-bottom:24px;font-size:14px;color:#35644F;text-decoration:none}
</style></head><body><div class="wrap">
<a class="back" href="/">← Back to Penny</a>
%s
</div></body></html>`, title, body)
}

// legalEffectiveDate is the "Effective:" date shown on both legal pages, in the
// form "Month D, YYYY". Set it to the day a change to either page reaches main.
const legalEffectiveDate = "December 13, 2026"

func handlePrivacyPolicy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, legalPageHTML("Privacy Policy", `
<h1>Privacy Policy</h1>
<p class="updated">Effective: `+legalEffectiveDate+`</p>

<p>Groflo, Inc. ("Groflo," "we," "us," or "our") makes a shared shopping list app, with Penny, our AI assistant. This policy tells you what we collect, how we use it, and what you control. We wrote it in plain English and we mean it.</p>

<h2>1. Account and the Rally ecosystem</h2>
<p>Your Groflo account is part of the <strong>Rally ecosystem</strong>, a shared identity layer that lets one Rally login work across Groflo and other Rally apps. <strong>Your account is shared. Your shopping list is not.</strong> Other Rally apps cannot read your list, your dietary preferences, your household, or your messages with Penny.</p>
<p>When you create a Groflo account we record your email and display name as provided by Rally sign-in.</p>

<h2>2. Texting</h2>
<p>Groflo does not send or receive text messages and does not collect phone numbers.</p>

<h2>3. Information we collect</h2>
<ul>
<li><strong>Email and name</strong> — used to identify your account and to address you in the app.</li>
<li><strong>Shopping list data</strong> — items you add by app or email, your edits, and your check-offs.</li>
<li><strong>Household relationships</strong> — who you share lists with.</li>
<li><strong>Brand preferences and dietary attributes</strong> — saved when you correct Penny or set them in Settings.</li>
<li><strong>Receipts you upload</strong> — to verify swap rebates. We extract the line items and store the parsed data; the original image is deleted within 30 days.</li>
<li><strong>Usage data</strong> — page views, feature usage, and error reports, used to keep Penny working.</li>
</ul>

<h2>4. Service providers</h2>
<p>We share the minimum data needed with the providers who run the service. Each provider sees only the slice of data they need.</p>
<ul>
<li><strong>Anthropic</strong> — runs the AI that turns your messages into list items. Your messages are sent for processing. Anthropic does not train its models on your data.</li>
<li><strong>Stripe</strong> — processes payments from brand partners. Stripe is also the payments backbone for the Rally ecosystem.</li>
<li><strong>Railway</strong> — hosts the Groflo backend.</li>
<li><strong>Clerk</strong> — runs Rally sign-in.</li>
<li><strong>SendGrid</strong> — sends transactional emails (for example, invitations and receipts), and receives the emails you forward to Penny so she can add their items to your list.</li>
<li><strong>Google and OpenAI</strong> — backup services that read your messages and receipt photos only when Anthropic is unavailable, to turn them into list items. Google also suggests addresses as you type one.</li>
<li><strong>Photos</strong> — a photo you add (of a list, a recipe or a receipt) goes to Anthropic, or to Google or OpenAI as backup, to read the items in it. Receipt photos are also checked for signs of editing before a rebate is paid; a receipt that fails the check earns no rebate.</li>
<li><strong>PostHog</strong> — product analytics: the names of events such as adding items, sharing a list, or accepting or declining a swap, with counts and how something was shared, tied to your Groflo account ID. PostHog also records the page address and browser type with each event. It never receives money amounts, brand names or deals, and it does not record page views or clicks on its own. Used to improve the app.</li>
<li><strong>Sentry</strong> — error reports from the app, so we can fix crashes.</li>
</ul>
<p>We do not use Google Analytics or advertising trackers.</p>

<h2>5. How we use your data</h2>
<ul>
<li>To verify your identity and keep your account secure.</li>
<li>To organize your list, learn your brand preferences, and respect your dietary attributes.</li>
<li>To pay you brand swap rebates you have earned.</li>
<li>To improve Penny — but only with anonymized, aggregated data, never your individual list.</li>
</ul>

<h2>6. Brand partners and rebates</h2>
<p>Groflo is free for shoppers because brands pay to suggest products on your list. Suggestions are always labeled. Brand partners <strong>never</strong> see your name, your email, your address, or your individual list. They see aggregated, anonymized statistics about how often their products are chosen across the whole Groflo population.</p>

<h2>7. Data retention</h2>
<p>We keep your account data while your account is active. You can delete individual list items at any time in the app.</p>
<p>You can delete your account in the app: open Settings and tap Delete my account. You are signed out everywhere and taken out of your household right away, and rebates not yet paid to you are canceled. Within 30 days we delete your personal data. We keep only what brand billing and the law require: the records of swaps, rebates and payouts, and the receipt lines that proved a purchase, with your name and email removed. Deleting your Groflo account does not delete your Rally sign-in, which other Rally apps use.</p>

<h2>8. Security</h2>
<p>We protect your data with encrypted connections (TLS), HttpOnly session cookies, and industry-standard server hardening. We do not store payment card numbers; Stripe does.</p>

<h2>9. Your rights</h2>
<p>You have the right to access, correct, export, or delete your personal data at any time. To get a copy of your data, open Settings and tap Download my data. We prepare a file with your profile, list, saved lists, swaps, rebates, receipt details, what Penny has learned about you and your settings. The download link works for 24 hours. To delete your account, open Settings and tap Delete my account. California residents have additional rights under the CCPA, including the right not to be discriminated against for exercising those rights. We do not sell or share personal information as those terms are defined under the CCPA. To exercise any other right, or if you cannot sign in, email <a href="mailto:privacy@groflo.io">privacy@groflo.io</a>.</p>

<h2>10. Children</h2>
<p>Groflo is not for children under 13 and we do not knowingly collect data from children under 13.</p>

<h2>11. Changes</h2>
<p>When we make material changes to this policy we will notify you by email or by an in-app notice before the changes take effect. The "Effective" date at the top of this page always reflects the current version.</p>

<h2>12. Contact</h2>
<p>Questions or requests: <a href="mailto:privacy@groflo.io">privacy@groflo.io</a>.</p>
`))
}

func handleTerms(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, legalPageHTML("Terms of Service", `
<h1>Terms of Service</h1>
<p class="updated">Effective: `+legalEffectiveDate+`</p>

<p>These terms cover your use of <strong>Groflo</strong>, the shared shopping list service operated by Groflo, Inc., and your conversations with <strong>Penny</strong>, our AI assistant. Read them. By using Groflo you accept them.</p>

<h2>1. The service</h2>
<p>Groflo lets you and your household share a single shopping list. You can add items by typing in the app or by emailing Penny. Penny uses AI to organize your list, learn your brand preferences, and surface savings.</p>

<h2>2. Your account and the Rally ecosystem</h2>
<p>Your Groflo account is part of the Rally ecosystem. One Rally login works across Groflo and other Rally apps. Your shopping list, household, dietary preferences, and messages with Penny are private to Groflo and are not shared with other Rally apps.</p>
<p>You are responsible for keeping your account credentials secure. Tell us right away if you think someone else has access to your account.</p>

<h2>3. No texting</h2>
<p>Groflo does not send or receive text messages. For help, email <a href="mailto:support@groflo.io">support@groflo.io</a>.</p>

<h2>4. Your content</h2>
<p>You own your shopping list, your household, and the messages you send Penny. You give Groflo a limited license to store and display that content as needed to run the service. We will never sell your individual content.</p>

<h2>5. Brand suggestions and swap rebates</h2>
<p>Groflo is free because brands pay to suggest products on your list. Brand suggestions are always labeled. You are never required to accept a suggestion.</p>
<p>When you accept a swap that includes a rebate, the rebate appears in Earnings. We pay rebates after we verify the purchase. Rebate amounts and availability may change at any time.</p>

<h2>6. Acceptable use</h2>
<p>Use Groflo to manage your household's shopping. Do not use it to harass other users, to send unsolicited commercial messages, to scrape brand data, or to break the law. We may suspend accounts that abuse the service.</p>

<h2>7. Eligibility</h2>
<p>You must be at least 13 years old to use Groflo.</p>

<h2>8. Termination</h2>
<p>You can delete your account at any time in the app: open Settings and tap Delete my account. If you cannot sign in, email <a href="mailto:privacy@groflo.io">privacy@groflo.io</a>. We may suspend or terminate your account if you violate these terms or if we are required to by law. After termination, your data is deleted as described in the Privacy Policy.</p>

<h2>9. Disclaimers</h2>
<p>Groflo and Penny are provided "as is" and "as available." We do not guarantee that the service will be uninterrupted, error-free, or that brand suggestions will be accurate or available. Penny is an AI assistant and may make mistakes. Always check labels for allergens.</p>

<h2>10. Limitation of liability</h2>
<p>To the fullest extent permitted by law, Groflo, Inc., its officers, employees, and partners are not liable for any indirect, incidental, special, consequential, or punitive damages, or any loss of profits or revenues, arising from your use of the service. Our total liability for any claim is limited to one hundred US dollars ($100).</p>

<h2>11. Governing law and disputes</h2>
<p>These terms are governed by the laws of the State of Delaware, without regard to conflict-of-laws rules. Disputes will be resolved in the state or federal courts located in Delaware, except where you have a non-waivable right to bring claims in your local jurisdiction.</p>

<h2>12. Changes</h2>
<p>We may update these terms. When we do, we will post the updated terms here and update the Effective date. If the changes are material, we will notify you in the app or by email before they take effect. Continued use of Groflo after the changes take effect means you accept them.</p>

<h2>13. Contact</h2>
<p>Questions about these terms: <a href="mailto:legal@groflo.io">legal@groflo.io</a>. Support: <a href="mailto:support@groflo.io">support@groflo.io</a>.</p>
`))
}

// handleList routes requests under /api/list:
//
//	GET  /api/list              → list all items for the user
//	POST /api/list              → add a single item
//	POST /api/list/parse        → parse free-form text with Claude and bulk-add items
//	PATCH /api/list/{id}/toggle → toggle checked
//	DELETE /api/list/{id}       → remove an item
