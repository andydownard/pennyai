package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// BRN-9: PUT and POST /brand/deals validate money fields, whitelist status
// transitions inside the UPDATE itself, and send an edited approved deal back
// to admin review so a live deal's allergen text, why bullets or discount never
// change without a fresh approval.

const (
	brn9MsgStatus      = "Status must be active or paused."
	brn9MsgMixed       = "Change status and content in separate requests."
	brn9MsgDiscountCap = "Discount cannot exceed $100.00."
	brn9MsgBudgetLow   = "Budget must be at least the discount plus the $1.50 fee."
	brn9MsgBudgetCap   = "Budget cannot exceed $1,000,000.00."
	brn9MsgPauseResume = "Deal cannot be paused or resumed from its current status."
	brn9MsgClosed      = "Deal can no longer be edited."
	brn9MsgNotApproved = "Deal must be approved by admin before it can go live"
	brn9MsgReReview    = "Deal updated and sent for review. It is offline until approved."
	brn9MsgUpdated     = "Deal updated"
	brn9MsgTooMany     = "Too many deal changes. Try again later."
)

func brn9Put(server *Server, cookie *http.Cookie, dealID int, body map[string]interface{}) (int, map[string]interface{}) {
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	rr := doRequest(server.handleBrandDeals, "PUT", fmt.Sprintf("/brand/deals/%d", dealID), body, cookies)
	return rr.Code, parseJSON(rr)
}

type brn9Row struct {
	status, reviewStatus, allergenNotes, whyBullets string
	discount, budget                                int
}

func brn9Load(t *testing.T, server *Server, dealID int) brn9Row {
	t.Helper()
	var r brn9Row
	if err := server.db.QueryRow(
		`SELECT status, COALESCE(review_status,''), allergen_notes, why_bullets::text, discount_cents, total_budget_cents
		 FROM brand_deals WHERE id = ?`, dealID,
	).Scan(&r.status, &r.reviewStatus, &r.allergenNotes, &r.whyBullets, &r.discount, &r.budget); err != nil {
		t.Fatalf("load deal %d: %v", dealID, err)
	}
	return r
}

func brn9Brand(t *testing.T, server *Server, name string) *http.Cookie {
	t.Helper()
	cookie, brandID := brandRegister(t, server, strings.ToLower(name)+"@brand.com", "password123", name)
	// Funded, so its deals are offered and accepted (the ledger pauses
	// swaps a brand cannot pay the fee and rebate for).
	if err := server.creditTestDeposit(strconv.Itoa(brandID), 100000); err != nil {
		t.Fatalf("fund %s: %v", name, err)
	}
	return cookie
}

// brn9Shopper inserts a shopper whose deal slider shows every swap, with the
// given allergens, and returns the user id. The account is two days old: a
// newer one is offered no sponsored swap (sponsoredSwapMinAccountAge).
func brn9Shopper(t *testing.T, server *Server, id string, allergens string) string {
	t.Helper()
	if _, err := server.db.Exec("INSERT INTO users (id, penny_slider, penny_deals, created_at) VALUES (?, 0, 1, datetime('now', '-2 days'))", id); err != nil {
		t.Fatalf("insert user %s: %v", id, err)
	}
	if allergens != "" {
		if _, err := server.db.Exec("INSERT INTO user_dietary_profiles (user_id, allergens, diets) VALUES (?, ?, '[]')", id, allergens); err != nil {
			t.Fatalf("insert allergens for %s: %v", id, err)
		}
	}
	return id
}

var brn9ItemSeq int64 = 7000

// brn9Offered reports whether the shopper is offered dealID for the test
// deal's competitor product.
func brn9Offered(t *testing.T, server *Server, userID string, dealID int) bool {
	t.Helper()
	itemID := int(atomic.AddInt64(&brn9ItemSeq, 1))
	if _, err := server.db.Exec("INSERT INTO list_items (id, user_id, name, department, checked) VALUES (?, ?, 'Competitor Cola 12pk', 'Beverages', 0)", itemID, userID); err != nil {
		t.Fatalf("insert list item: %v", err)
	}
	swap := server.checkDealsForItems(userID, []ListItem{{ID: itemID, Name: "Competitor Cola 12pk", Department: "Beverages"}})
	return swap != nil && swap.DealID == dealID
}

func brn9AdminReview(t *testing.T, server *Server, dealID int, action string) {
	t.Helper()
	admin := loginAdmin(t, server)
	rr := doRequest(server.handleAdminDealReview, "POST", fmt.Sprintf("/api/admin/deals/%d/review", dealID),
		map[string]interface{}{"action": action, "note": "reviewed"}, []*http.Cookie{admin})
	if rr.Code != http.StatusOK {
		t.Fatalf("admin %s deal %d: got %d: %s", action, dealID, rr.Code, rr.Body.String())
	}
}

func TestUpdateDeal_RejectsNegativeAndZeroMoney(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "MoneyCo")
	dealID := createTestDeal(t, server, cookie)
	before := brn9Load(t, server, dealID)

	cases := []struct {
		body map[string]interface{}
		want string
	}{
		{map[string]interface{}{"discount_cents": -100}, "Minimum discount for"},
		{map[string]interface{}{"discount_cents": 0}, "Minimum discount for"},
		{map[string]interface{}{"discount_cents": 1}, "Minimum discount for"},
		{map[string]interface{}{"discount_cents": 10000000}, brn9MsgDiscountCap},
		{map[string]interface{}{"daily_budget_cents": -1}, brn9MsgBudgetLow},
		{map[string]interface{}{"daily_budget_cents": 0}, brn9MsgBudgetLow},
		{map[string]interface{}{"daily_budget_cents": 100000001}, brn9MsgBudgetCap},
	}
	for _, c := range cases {
		code, body := brn9Put(server, cookie, dealID, c.body)
		if code != http.StatusBadRequest {
			t.Errorf("PUT %v: got %d, want 400", c.body, code)
			continue
		}
		if msg, _ := body["error"].(string); !strings.HasPrefix(msg, c.want) {
			t.Errorf("PUT %v: error %q, want %q", c.body, msg, c.want)
		}
	}
	if after := brn9Load(t, server, dealID); after != before {
		t.Errorf("row changed by refused PUTs: before %+v after %+v", before, after)
	}
}

func TestUpdateDeal_TierMinimumKeepsExtraKeys(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "TierCo")
	dealID := createTestDeal(t, server, cookie)
	code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"discount_cents": 1})
	if code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", code)
	}
	for _, k := range []string{"min_discount_cents", "tier", "category_id"} {
		if _, ok := body[k]; !ok {
			t.Errorf("tier-minimum refusal lacks key %q: %v", k, body)
		}
	}
}

func TestUpdateDeal_MergedMoneyValidation(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "MergeCo")
	dealID := createTestDeal(t, server, cookie) // discount 150, budget 10000

	// Budget-only edit below the stored discount plus the $1.50 fee.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 299}); code != http.StatusBadRequest || body["error"] != brn9MsgBudgetLow {
		t.Errorf("budget 299 under stored discount 150 + fee 150: got %d %v, want 400 %q", code, body, brn9MsgBudgetLow)
	}
	// Discount-only edit above the stored budget less the fee.
	if code, _ := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 350}); code != http.StatusOK {
		t.Fatalf("budget 350: got %d, want 200", code)
	}
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"discount_cents": 300}); code != http.StatusBadRequest || body["error"] != brn9MsgBudgetLow {
		t.Errorf("discount 300 + fee over stored budget 350: got %d %v, want 400 %q", code, body, brn9MsgBudgetLow)
	}
	if r := brn9Load(t, server, dealID); r.discount != 150 || r.budget != 350 || r.status != "active" {
		t.Errorf("row after refused discount: %+v", r)
	}

	// A status-only PUT on a deal whose stored money is invalid still works.
	server.db.Exec("UPDATE brand_deals SET discount_cents = -5, total_budget_cents = 0 WHERE id = ?", dealID)
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"status": "paused"}); code != http.StatusOK {
		t.Errorf("pause with invalid stored money: got %d %v, want 200", code, body)
	}
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"status": "active"}); code != http.StatusOK {
		t.Errorf("resume with invalid stored money: got %d %v, want 200", code, body)
	}
}

// A legacy deal stored with total_budget_cents = 0 has an unlimited budget,
// so a discount-only edit is not "over the budget".
func TestUpdateDeal_DiscountOnlyOnUnlimitedLegacyBudget(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "LegacyCo")
	dealID := createTestDeal(t, server, cookie)
	server.db.Exec("UPDATE brand_deals SET total_budget_cents = 0 WHERE id = ?", dealID)

	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"discount_cents": 300}); code != http.StatusOK {
		t.Fatalf("discount edit on unlimited budget: got %d %v, want 200", code, body)
	}
	if r := brn9Load(t, server, dealID); r.discount != 300 || r.budget != 0 {
		t.Errorf("row %+v, want discount 300 with budget still 0 (unlimited)", r)
	}
}

func TestUpdateDeal_AllergenEditOnApprovedDealGoesBackToReview(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "AllergenCo")
	dealID := createTestDeal(t, server, cookie)
	server.db.Exec(`UPDATE brand_deals SET allergen_notes = 'Contains peanut', reviewed_by = 'admin-1',
		review_note = 'ok', reviewed_at = '2026-01-02T03:04:05Z' WHERE id = ?`, dealID)

	allergic := brn9Shopper(t, server, "priya", `["peanut"]`)
	if brn9Offered(t, server, allergic, dealID) {
		t.Fatal("setup: peanut household offered a deal whose notes contain peanut")
	}
	if !brn9Offered(t, server, brn9Shopper(t, server, "control", ""), dealID) {
		t.Fatal("setup: household with no allergens not offered the active deal")
	}

	code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"allergen_notes": ""})
	if code != http.StatusOK {
		t.Fatalf("PUT allergen_notes '': got %d %v, want 200", code, body)
	}
	if body["message"] != brn9MsgReReview || body["status"] != "pending_review" {
		t.Errorf("response %v, want message %q and status pending_review", body, brn9MsgReReview)
	}
	r := brn9Load(t, server, dealID)
	if r.status != "pending_review" || r.reviewStatus != "pending" {
		t.Errorf("row status %q review %q, want pending_review/pending", r.status, r.reviewStatus)
	}
	if brn9Offered(t, server, allergic, dealID) {
		t.Error("peanut household offered the deal after its allergen notes were blanked")
	}
	if brn9Offered(t, server, brn9Shopper(t, server, "nadia", ""), dealID) {
		t.Error("household with no allergens offered a deal that is in review")
	}

	// The brand's PUT never writes the prior approval's review fields.
	var reviewedBy, reviewNote, reviewedAt string
	server.db.QueryRow("SELECT COALESCE(reviewed_by,''), COALESCE(review_note,''), COALESCE(reviewed_at,'') FROM brand_deals WHERE id = ?", dealID).
		Scan(&reviewedBy, &reviewNote, &reviewedAt)
	if reviewedBy != "admin-1" || reviewNote != "ok" || reviewedAt == "" {
		t.Errorf("review fields changed by brand PUT: by %q note %q at %q", reviewedBy, reviewNote, reviewedAt)
	}
}

func TestUpdateDeal_WhyBulletsAndDiscountEditAlsoReReview(t *testing.T) {
	for _, body := range []map[string]interface{}{
		{"why_bullets": `["Now with less sugar"]`},
		{"discount_cents": 200},
	} {
		server := newTestServer(t)
		cookie := brn9Brand(t, server, "BulletCo")
		dealID := createTestDeal(t, server, cookie)
		code, resp := brn9Put(server, cookie, dealID, body)
		if code != http.StatusOK || resp["message"] != brn9MsgReReview || resp["status"] != "pending_review" {
			t.Errorf("PUT %v: got %d %v, want 200 re-review", body, code, resp)
		}
		if r := brn9Load(t, server, dealID); r.status != "pending_review" || r.reviewStatus != "pending" {
			t.Errorf("PUT %v: row %q/%q, want pending_review/pending", body, r.status, r.reviewStatus)
		}
	}
}

func TestUpdateDeal_UnchangedValueStaysLive(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "SameCo")
	dealID := createTestDeal(t, server, cookie)
	server.db.Exec(`UPDATE brand_deals SET allergen_notes = 'Contains milk', why_bullets = '["Tastes great"]'::jsonb WHERE id = ?`, dealID)
	stored := brn9Load(t, server, dealID)

	code, body := brn9Put(server, cookie, dealID, map[string]interface{}{
		"discount_cents": stored.discount,
		"allergen_notes": stored.allergenNotes,
		"why_bullets":    `["Tastes great"]`,
	})
	if code != http.StatusOK || body["message"] != brn9MsgUpdated {
		t.Errorf("no-op PUT: got %d %v, want 200 %q", code, body, brn9MsgUpdated)
	}
	if r := brn9Load(t, server, dealID); r.status != "active" || r.reviewStatus != "approved" {
		t.Errorf("no-op PUT moved deal to %q/%q, want active/approved", r.status, r.reviewStatus)
	}
}

func TestUpdateDeal_BudgetOnlyEditStaysLive(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "BudgetCo")
	dealID := createTestDeal(t, server, cookie)
	code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 20000})
	if code != http.StatusOK || body["message"] != brn9MsgUpdated {
		t.Fatalf("budget edit: got %d %v", code, body)
	}
	if _, has := body["status"]; has {
		t.Errorf("budget-only edit response carries status: %v", body)
	}
	if r := brn9Load(t, server, dealID); r.status != "active" || r.budget != 20000 {
		t.Errorf("row %+v, want active with budget 20000", r)
	}
}

func TestUpdateDeal_EditOnPendingDealStaysPending(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "PendingCo")
	dealID := createTestDeal(t, server, cookie)
	server.db.Exec("UPDATE brand_deals SET status = 'pending_review', review_status = 'pending' WHERE id = ?", dealID)

	for i := 0; i < 2; i++ { // twice: same result, no duplicate effect
		code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"allergen_notes": "Contains soy", "discount_cents": 200})
		if code != http.StatusOK || body["message"] != brn9MsgUpdated {
			t.Errorf("edit %d on pending deal: got %d %v, want 200 %q", i, code, body, brn9MsgUpdated)
		}
		if r := brn9Load(t, server, dealID); r.status != "pending_review" || r.reviewStatus != "pending" || r.discount != 200 {
			t.Errorf("edit %d: row %+v, want pending_review/pending discount 200", i, r)
		}
	}

	// A paused approved deal goes back to review and the brand cannot resume it.
	paused := createTestDeal(t, server, cookie)
	if code, _ := brn9Put(server, cookie, paused, map[string]interface{}{"status": "paused"}); code != http.StatusOK {
		t.Fatalf("pause: got %d", code)
	}
	code, body := brn9Put(server, cookie, paused, map[string]interface{}{"discount_cents": 200})
	if code != http.StatusOK || body["message"] != brn9MsgReReview {
		t.Errorf("discount edit on paused approved deal: got %d %v", code, body)
	}
	if r := brn9Load(t, server, paused); r.status != "pending_review" || r.reviewStatus != "pending" {
		t.Errorf("paused approved deal after edit: %q/%q, want pending_review/pending", r.status, r.reviewStatus)
	}
	code, body = brn9Put(server, cookie, paused, map[string]interface{}{"status": "active"})
	if code != http.StatusForbidden || body["error"] != brn9MsgNotApproved {
		t.Errorf("resume of deal in review: got %d %v, want 403 %q", code, body, brn9MsgNotApproved)
	}
}

// A deal can be live without review_status 'approved': the admin Overview
// toggle PUTs status 'active' through /api/admin/deals and leaves
// review_status alone. A content edit on such a deal must still go to review.
func TestUpdateDeal_LiveDealWithoutApprovalFlagReReviews(t *testing.T) {
	for _, review := range []string{"pending", ""} {
		server := newTestServer(t)
		cookie := brn9Brand(t, server, "LiveCo")
		dealID := createTestDeal(t, server, cookie)
		server.db.Exec("UPDATE brand_deals SET status = 'active', review_status = ?, allergen_notes = 'Contains peanut' WHERE id = ?", review, dealID)
		allergic := brn9Shopper(t, server, "priya-"+review+"x", `["peanut"]`)

		code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"allergen_notes": "Allergen friendly"})
		if code != http.StatusOK || body["message"] != brn9MsgReReview || body["status"] != "pending_review" {
			t.Errorf("review %q: PUT allergen_notes on live deal: got %d %v, want 200 %q with status pending_review", review, code, body, brn9MsgReReview)
		}
		if r := brn9Load(t, server, dealID); r.status != "pending_review" || r.reviewStatus != "pending" {
			t.Errorf("review %q: row %q/%q, want pending_review/pending", review, r.status, r.reviewStatus)
		}
		if brn9Offered(t, server, allergic, dealID) {
			t.Errorf("review %q: peanut household offered the deal after its allergen notes changed", review)
		}
	}

	// A paused deal without the approval flag: a discount edit sends it to review.
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "PausedLiveCo")
	dealID := createTestDeal(t, server, cookie)
	server.db.Exec("UPDATE brand_deals SET status = 'paused', review_status = 'pending' WHERE id = ?", dealID)
	code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"discount_cents": 200})
	if code != http.StatusOK || body["message"] != brn9MsgReReview || body["status"] != "pending_review" {
		t.Errorf("discount edit on paused/pending deal: got %d %v, want 200 %q", code, body, brn9MsgReReview)
	}
	if r := brn9Load(t, server, dealID); r.status != "pending_review" || r.reviewStatus != "pending" || r.discount != 200 {
		t.Errorf("paused/pending deal after edit: %+v, want pending_review/pending discount 200", r)
	}
}

func TestUpdateDeal_StatusWhitelist(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "StatusCo")
	dealID := createTestDeal(t, server, cookie)
	for _, s := range []string{"deleted", "rejected", "pending_review", "banana", ""} {
		code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"status": s})
		if code != http.StatusBadRequest || body["error"] != brn9MsgStatus {
			t.Errorf("status %q: got %d %v, want 400 %q", s, code, body, brn9MsgStatus)
		}
	}
	if r := brn9Load(t, server, dealID); r.status != "active" {
		t.Errorf("status after refused PUTs: %q, want active", r.status)
	}
}

func TestUpdateDeal_StatusWithContentRejected(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "MixCo")
	dealID := createTestDeal(t, server, cookie)
	code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"status": "paused", "allergen_notes": ""})
	if code != http.StatusBadRequest || body["error"] != brn9MsgMixed {
		t.Errorf("status with content: got %d %v, want 400 %q", code, body, brn9MsgMixed)
	}
	if r := brn9Load(t, server, dealID); r.status != "active" {
		t.Errorf("status %q, want active", r.status)
	}
}

func TestUpdateDeal_CannotResurrectDeletedOrRejected(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "ZombieCo")

	deleted := createTestDeal(t, server, cookie)
	if rr := doRequest(server.handleBrandDeals, "DELETE", fmt.Sprintf("/brand/deals/%d", deleted), nil, []*http.Cookie{cookie}); rr.Code != http.StatusOK {
		t.Fatalf("delete: %d", rr.Code)
	}
	for _, s := range []string{"paused", "active"} {
		code, body := brn9Put(server, cookie, deleted, map[string]interface{}{"status": s})
		if code != http.StatusConflict || body["error"] != brn9MsgPauseResume {
			t.Errorf("deleted deal -> %s: got %d %v, want 409 %q", s, code, body, brn9MsgPauseResume)
		}
	}
	code, body := brn9Put(server, cookie, deleted, map[string]interface{}{"daily_budget_cents": 20000})
	if code != http.StatusConflict || body["error"] != brn9MsgClosed {
		t.Errorf("edit of deleted deal: got %d %v, want 409 %q", code, body, brn9MsgClosed)
	}
	if r := brn9Load(t, server, deleted); r.status != "deleted" || r.budget != 10000 {
		t.Errorf("deleted deal now %+v", r)
	}

	// Admin-rejected deal.
	rr := doRequest(server.handleBrandDeals, "POST", "/brand/deals", map[string]interface{}{
		"competitor_product": "Store Cola", "offer_brand": "ZombieCo", "offer_product": "Zombie Cola",
		"discount_cents": 150, "daily_budget_cents": 5000,
	}, []*http.Cookie{cookie})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rr.Code, rr.Body.String())
	}
	rejected := int(parseJSON(rr)["id"].(float64))
	brn9AdminReview(t, server, rejected, "reject")
	if code, body := brn9Put(server, cookie, rejected, map[string]interface{}{"status": "paused"}); code != http.StatusConflict || body["error"] != brn9MsgPauseResume {
		t.Errorf("rejected deal -> paused: got %d %v, want 409", code, body)
	}
	if code, _ := brn9Put(server, cookie, rejected, map[string]interface{}{"status": "active"}); code != http.StatusForbidden && code != http.StatusConflict {
		t.Errorf("rejected deal -> active: got %d, want 403 or 409", code)
	}
	if code, body := brn9Put(server, cookie, rejected, map[string]interface{}{"allergen_notes": "none"}); code != http.StatusConflict || body["error"] != brn9MsgClosed {
		t.Errorf("edit of rejected deal: got %d %v, want 409 %q", code, body, brn9MsgClosed)
	}
	if r := brn9Load(t, server, rejected); r.status != "rejected" {
		t.Errorf("rejected deal now %q", r.status)
	}
}

func TestUpdateDeal_PauseResumeHappyPathAndIdempotent(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "PauseCo")
	dealID := createTestDeal(t, server, cookie)
	steps := []struct {
		status string
		code   int
		after  string
	}{
		{"paused", http.StatusOK, "paused"},
		{"paused", http.StatusConflict, "paused"},
		{"active", http.StatusOK, "active"},
		{"active", http.StatusConflict, "active"},
	}
	for i, s := range steps {
		code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"status": s.status})
		if code != s.code {
			t.Errorf("step %d (%s): got %d %v, want %d", i, s.status, code, body, s.code)
		}
		if code == http.StatusConflict && body["error"] != brn9MsgPauseResume {
			t.Errorf("step %d: error %v, want %q", i, body["error"], brn9MsgPauseResume)
		}
		if code == http.StatusOK && body["message"] != brn9MsgUpdated {
			t.Errorf("step %d: message %v, want %q", i, body["message"], brn9MsgUpdated)
		}
		if r := brn9Load(t, server, dealID); r.status != s.after {
			t.Errorf("step %d: status %q, want %q", i, r.status, s.after)
		}
	}
}

func TestUpdateDeal_ConcurrentPauseExactlyOne(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "RaceCo")
	dealID := createTestDeal(t, server, cookie)
	var ok, conflict int64
	hammer(t, 10, func(int) {
		code, _ := brn9Put(server, cookie, dealID, map[string]interface{}{"status": "paused"})
		switch code {
		case http.StatusOK:
			atomic.AddInt64(&ok, 1)
		case http.StatusConflict:
			atomic.AddInt64(&conflict, 1)
		}
	})
	if ok != 1 || conflict != 9 {
		t.Errorf("concurrent pauses: %d ok, %d conflict; want 1 and 9", ok, conflict)
	}
	if r := brn9Load(t, server, dealID); r.status != "paused" {
		t.Errorf("final status %q, want paused", r.status)
	}
}

func TestUpdateDeal_OtherBrandCannotEdit(t *testing.T) {
	server := newTestServer(t)
	owner := brn9Brand(t, server, "OwnerCo")
	other := brn9Brand(t, server, "OtherCo")
	dealID := createTestDeal(t, server, owner)
	before := brn9Load(t, server, dealID)

	for _, body := range []map[string]interface{}{
		{"status": "paused"}, {"allergen_notes": ""}, {"daily_budget_cents": 20000},
	} {
		if code, _ := brn9Put(server, other, dealID, body); code != http.StatusNotFound {
			t.Errorf("other brand PUT %v: got %d, want 404", body, code)
		}
	}
	if code, _ := brn9Put(server, nil, dealID, map[string]interface{}{"status": "paused"}); code != http.StatusUnauthorized {
		t.Errorf("no cookie: got %d, want 401", code)
	}
	if after := brn9Load(t, server, dealID); after != before {
		t.Errorf("row changed: before %+v after %+v", before, after)
	}
}

func TestUpdateDeal_ReReviewedDealCanBeApprovedAgain(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "AgainCo")
	dealID := createTestDeal(t, server, cookie)
	if code, _ := brn9Put(server, cookie, dealID, map[string]interface{}{"allergen_notes": "Contains milk"}); code != http.StatusOK {
		t.Fatalf("edit: %d", code)
	}
	brn9AdminReview(t, server, dealID, "approve")
	if r := brn9Load(t, server, dealID); r.status != "active" || r.reviewStatus != "approved" || r.allergenNotes != "Contains milk" {
		t.Errorf("after re-approval: %+v", r)
	}
	if !brn9Offered(t, server, brn9Shopper(t, server, "after", ""), dealID) {
		t.Error("re-approved deal is not offered")
	}
}

func TestUpdateDeal_ResponseShapeBackwardCompatible(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "ShapeCo")
	dealID := createTestDeal(t, server, cookie)
	code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 12000})
	if code != http.StatusOK || body["message"] != brn9MsgUpdated {
		t.Errorf("plain edit: got %d %v, want message %q", code, body, brn9MsgUpdated)
	}
	code, body = brn9Put(server, cookie, dealID, map[string]interface{}{"discount_cents": 175})
	if code != http.StatusOK || body["message"] != brn9MsgReReview || body["status"] != "pending_review" {
		t.Errorf("re-review edit: got %d %v", code, body)
	}
}

func TestUpdateDeal_AcceptAfterReReviewRefused(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "LindaCo")
	dealID := createTestDeal(t, server, cookie)
	server.db.Exec("INSERT INTO users (id) VALUES ('linda')")
	server.db.Exec("UPDATE users SET penny_deals = 1") // Show sponsored deals on (raw test insert skips new-user init)
	token, _ := server.sessions.CreateSession("linda", "", "clerk")
	shopper := []*http.Cookie{{Name: "session", Value: token}}
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (1, 'linda', 'Competitor Cola 12pk', 'Beverages')")
	seedSwapOffer(t, server, "linda", dealID, 1)

	if code, _ := brn9Put(server, cookie, dealID, map[string]interface{}{"discount_cents": 200}); code != http.StatusOK {
		t.Fatalf("brand edit: %d", code)
	}
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "accept_swap", "swap_deal_id": dealID, "swap_item_id": 1}, shopper)
	if rr.Code != http.StatusBadRequest || parseJSON(rr)["error"] != "Deal no longer available" {
		t.Errorf("accept of deal in review: got %d %s, want 400 'Deal no longer available'", rr.Code, rr.Body.String())
	}
	var accepted, spent int
	server.db.QueryRow("SELECT COUNT(*) FROM swap_events WHERE deal_id = ? AND action = 'accepted'", dealID).Scan(&accepted)
	server.db.QueryRow("SELECT budget_spent_cents FROM brand_deals WHERE id = ?", dealID).Scan(&spent)
	if accepted != 0 || spent != 0 {
		t.Errorf("accepted events %d, budget spent %d; want 0 and 0", accepted, spent)
	}
}

// Guard (passes on base): a rebate accepted before the deal went back to review
// can still be verified and paid.
func TestFullyFree_AcceptedRebateSurvivesReReview(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "FreeCo")
	rr := doRequest(server.handleBrandDeals, "POST", "/brand/deals", map[string]interface{}{
		"competitor_product": "milk", "offer_brand": "Acme", "offer_product": "Acme Organic Milk",
		"deal_type": "fully_free", "max_rebate_cents": 500, "upc": "012345678901",
		"daily_budget_cents": 5000,
	}, []*http.Cookie{cookie})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rr.Code, rr.Body.String())
	}
	dealID := int(parseJSON(rr)["id"].(float64))
	server.db.Exec("UPDATE brand_deals SET status = 'active', review_status = 'approved' WHERE id = ?", dealID)

	server.db.Exec("INSERT INTO users (id, clerk_user_id, created_at) VALUES ('user-1', 'clerk-user-1', datetime('now', '-4 days'))")
	server.db.Exec("UPDATE users SET penny_deals = 1") // Show sponsored deals on (raw test insert skips new-user init)
	token, _ := server.sessions.CreateSession("user-1", "", "clerk")
	shopper := []*http.Cookie{{Name: "session", Value: token}}
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (1, 'user-1', 'Milk', 'Dairy')")
	seedSwapOffer(t, server, "user-1", dealID, 1)
	rr = doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "accept_swap", "swap_deal_id": dealID, "swap_item_id": 1}, shopper)
	if rr.Code != http.StatusCreated {
		t.Fatalf("accept: %d %s", rr.Code, rr.Body.String())
	}

	if code, _ := brn9Put(server, cookie, dealID, map[string]interface{}{"discount_cents": 450}); code != http.StatusOK {
		t.Fatalf("brand edit: %d", code)
	}

	var rebateID int
	server.db.QueryRow("SELECT id FROM swap_rebates WHERE deal_id = ?", dealID).Scan(&rebateID)
	seedVerifiedReceiptClaim(t, server, "user-1", rebateID, 499)
	rr = doRequest(server.handleFullyFreeReceiptVerify, "POST", "/api/receipt/verify",
		map[string]interface{}{"rebate_id": rebateID, "receipt_price_cents": 499}, shopper)
	if rr.Code != http.StatusOK {
		t.Fatalf("verify after re-review: got %d %s, want 200", rr.Code, rr.Body.String())
	}
}

func TestCreateDeal_RejectsNegativeOrMissingBudgetAndLowPlatformFee(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "CreateCo")
	base := func() map[string]interface{} {
		return map[string]interface{}{
			"competitor_product": "Store Cola", "offer_brand": "CreateCo", "offer_product": "Create Cola",
			"discount_cents": 150, "daily_budget_cents": 5000,
		}
	}
	post := func(body map[string]interface{}) (int, map[string]interface{}) {
		rr := doRequest(server.handleBrandDeals, "POST", "/brand/deals", body, []*http.Cookie{cookie})
		return rr.Code, parseJSON(rr)
	}

	refused := []struct {
		mutate func(map[string]interface{})
		want   string
	}{
		{func(b map[string]interface{}) { b["daily_budget_cents"] = -5 }, brn9MsgBudgetLow},
		{func(b map[string]interface{}) { delete(b, "daily_budget_cents") }, brn9MsgBudgetLow},
		{func(b map[string]interface{}) { b["daily_budget_cents"] = 0 }, brn9MsgBudgetLow},
		{func(b map[string]interface{}) { b["daily_budget_cents"] = 100 }, brn9MsgBudgetLow},
		{func(b map[string]interface{}) { b["daily_budget_cents"] = 100000001 }, brn9MsgBudgetCap},
		{func(b map[string]interface{}) { b["discount_cents"] = 10001; b["daily_budget_cents"] = 20000 }, brn9MsgDiscountCap},
	}
	for i, c := range refused {
		b := base()
		c.mutate(b)
		code, body := post(b)
		if code != http.StatusBadRequest || body["error"] != c.want {
			t.Errorf("case %d %v: got %d %v, want 400 %q", i, b, code, body, c.want)
		}
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_deals WHERE offer_brand = 'CreateCo'").Scan(&n)
	if n != 0 {
		t.Errorf("refused creates stored %d deals", n)
	}

	// The fee is Groflo's $1.50 on every deal (owner decision); a brand cannot change it.
	for _, c := range []struct {
		fee  interface{}
		want int
	}{{1, 150}, {99, 150}, {250, 150}, {nil, 150}} {
		b := base()
		b["deal_type"] = "fully_free"
		b["max_rebate_cents"] = 500
		b["upc"] = "012345678901"
		delete(b, "discount_cents")
		if c.fee != nil {
			b["platform_fee_cents"] = c.fee
		}
		code, body := post(b)
		if code != http.StatusCreated {
			t.Fatalf("fully_free fee %v: got %d %v", c.fee, code, body)
		}
		for _, k := range []string{"id", "status", "message"} {
			if _, ok := body[k]; !ok {
				t.Errorf("create response lacks %q: %v", k, body)
			}
		}
		if got, _ := body["platform_fee_cents"].(float64); int(got) != c.want {
			t.Errorf("fee %v: response platform_fee_cents %v, want %d", c.fee, body["platform_fee_cents"], c.want)
		}
		var stored int
		server.db.QueryRow("SELECT platform_fee_cents FROM brand_deals WHERE id = ?", int(body["id"].(float64))).Scan(&stored)
		if stored != c.want {
			t.Errorf("fee %v: stored %d, want %d", c.fee, stored, c.want)
		}
	}
}

func TestUpdateDeal_RateLimitPerBrand(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "BusyCo")
	quiet := brn9Brand(t, server, "QuietCo")
	dealID := createTestDeal(t, server, cookie) // 1 of 60
	for i := 0; i < 59; i++ {
		if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 10000 + i}); code != http.StatusOK {
			t.Fatalf("PUT %d: got %d %v, want 200", i, code, body)
		}
	}
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 20000}); code != http.StatusTooManyRequests || body["error"] != brn9MsgTooMany {
		t.Errorf("61st mutation (PUT): got %d %v, want 429 %q", code, body, brn9MsgTooMany)
	}
	rr := doRequest(server.handleBrandDeals, "POST", "/brand/deals", map[string]interface{}{
		"competitor_product": "Store Cola", "offer_brand": "BusyCo", "offer_product": "Busy Cola",
		"discount_cents": 150, "daily_budget_cents": 5000,
	}, []*http.Cookie{cookie})
	if body := parseJSON(rr); rr.Code != http.StatusTooManyRequests || body["error"] != brn9MsgTooMany {
		t.Errorf("61st mutation (POST): got %d %v, want 429 %q", rr.Code, body, brn9MsgTooMany)
	}
	if r := brn9Load(t, server, dealID); r.budget != 10058 {
		t.Errorf("budget %d, want 10058 (the refused PUT wrote nothing)", r.budget)
	}
	// Another brand is not limited.
	otherDeal := createTestDeal(t, server, quiet)
	if code, _ := brn9Put(server, quiet, otherDeal, map[string]interface{}{"daily_budget_cents": 20000}); code != http.StatusOK {
		t.Errorf("other brand PUT: got %d, want 200", code)
	}
}
