package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Account data (build requirement 6): "Download my data" and "Delete my
// account" in Penny settings. See account_data.go.

// adShopper signs in a shopper with an email, a Rally identity, a referral
// code and a solo household, as a Rally sign-in leaves them.
func adShopper(t *testing.T, server *Server, name string) (*http.Cookie, string) {
	t.Helper()
	cookie, id := loginPhonelessUser(t, server, name)
	adExec(t, server, "UPDATE users SET email = ?, clerk_user_id = ?, referral_code = ?, address = '12 Elm St' WHERE id = ?",
		strings.ToLower(name)+"@example.com", "clerk_"+id, "ref-"+id, id)
	adExec(t, server, "INSERT INTO auth_methods (user_id, provider, provider_id) VALUES (?, 'clerk', ?)", id, "clerk_"+id)
	return cookie, id
}

func adExec(t *testing.T, server *Server, q string, args ...interface{}) {
	t.Helper()
	if _, err := server.db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func adCount(t *testing.T, server *Server, q string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// adJoin moves joiner into host's household and returns its id.
func adJoin(t *testing.T, server *Server, joinerID, hostID string) int64 {
	t.Helper()
	hid := getUserHouseholdID(server.db, hostID)
	adExec(t, server, "DELETE FROM household_members WHERE user_id = ?", joinerID)
	adExec(t, server, "UPDATE users SET household_id = ? WHERE id = ?", hid, joinerID)
	adExec(t, server, "INSERT INTO household_members (household_id, user_id, role) VALUES (?, ?, 'member')", hid, joinerID)
	return hid
}

// adHouseDeal inserts an active deal with no brand owner (no brand money).
func adHouseDeal(t *testing.T, server *Server, discountCents int) int {
	t.Helper()
	var id int
	if err := server.db.QueryRow(`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents, status)
		VALUES ('Jif', 'Justin''s', 'Classic Peanut Butter', ?, 'active') RETURNING id`, discountCents).Scan(&id); err != nil {
		t.Fatalf("house deal: %v", err)
	}
	return id
}

// adAcceptedSwap records userID's accepted swap on dealID with a rebate of
// cents in status, and returns the swap event id.
func adAcceptedSwap(t *testing.T, server *Server, userID string, dealID, cents int, status string) int {
	t.Helper()
	var ev int
	if err := server.db.QueryRow("INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, 0, 'accepted') RETURNING id",
		userID, dealID).Scan(&ev); err != nil {
		t.Fatalf("accepted swap: %v", err)
	}
	adExec(t, server, "INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status) VALUES (?, ?, ?, ?, ?)",
		userID, ev, dealID, cents, status)
	return ev
}

// adProve records a verified receipt claim for swap event ev whose payout
// hold ends at heldUntil, on a receipt with one claimed and one other line.
// Returns the receipt id.
func adProve(t *testing.T, server *Server, userID string, dealID, ev int, heldUntil time.Time) int {
	t.Helper()
	var receiptID, lineID int
	if err := server.db.QueryRow("INSERT INTO receipts (user_id, image_hash, store_name) VALUES (?, ?, 'Kroger') RETURNING id",
		userID, fmt.Sprintf("ad-%d", ev)).Scan(&receiptID); err != nil {
		t.Fatalf("receipt: %v", err)
	}
	if err := server.db.QueryRow(`INSERT INTO receipt_line_items (receipt_id, raw_text, price_cents) VALUES (?, 'JUSTINS PB', 449) RETURNING id`,
		receiptID).Scan(&lineID); err != nil {
		t.Fatalf("line: %v", err)
	}
	adExec(t, server, "INSERT INTO receipt_line_items (receipt_id, raw_text, price_cents) VALUES (?, 'BANANAS', 129)", receiptID)
	adExec(t, server, `INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, payout_held_until, line_item_id)
		VALUES (?, ?, ?, ?, 'verified', CURRENT_TIMESTAMP, ?, ?)`,
		receiptID, ev, dealID, userID, heldUntil.UTC().Format("2006-01-02 15:04:05"), lineID)
	return receiptID
}

// adStatus is GET /api/account/export for cookie.
func adStatus(t *testing.T, server *Server, cookie *http.Cookie) map[string]interface{} {
	t.Helper()
	rr := doRequest(server.handleAccountExport, "GET", "/api/account/export", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/account/export: %d %s", rr.Code, rr.Body.String())
	}
	return parseJSON(rr)
}

func adRequestExport(t *testing.T, server *Server, cookie *http.Cookie) map[string]interface{} {
	t.Helper()
	rr := doRequest(server.handleAccountExport, "POST", "/api/account/export", map[string]interface{}{}, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /api/account/export: %d %s", rr.Code, rr.Body.String())
	}
	return parseJSON(rr)
}

func adDownload(server *Server, url string) (int, string) {
	rr := doRequest(server.handleAccountExportDownload, "GET", url, nil, nil)
	return rr.Code, rr.Body.String()
}

// adAsk is GET /api/account/delete: the alert's copy and its confirm token.
func adAsk(server *Server, cookie *http.Cookie) (int, map[string]interface{}) {
	rr := doRequest(server.handleAccountDelete, "GET", "/api/account/delete", nil, []*http.Cookie{cookie})
	return rr.Code, parseJSON(rr)
}

// adConfirm is POST /api/account/delete with confirm.
func adConfirm(server *Server, cookie *http.Cookie, confirm interface{}) (int, map[string]interface{}) {
	rr := doRequest(server.handleAccountDelete, "POST", "/api/account/delete", map[string]interface{}{"confirm": confirm}, []*http.Cookie{cookie})
	return rr.Code, parseJSON(rr)
}

// adDelete asks for the alert and confirms it, as the app does.
func adDelete(server *Server, cookie *http.Cookie) (int, map[string]interface{}) {
	code, ask := adAsk(server, cookie)
	if code != http.StatusOK {
		return code, ask
	}
	return adConfirm(server, cookie, ask["confirm"])
}

// adDeleteNow deletes userID's account as a confirmed delete does.
func adDeleteNow(t *testing.T, server *Server, userID string) {
	t.Helper()
	_, token, err := accountDeleteTerms(server.db, userID)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.deleteAccount(userID, token); err != nil {
		t.Fatal(err)
	}
}

// adReadyFile requests a file for cookie, runs the job and returns the
// download link.
func adReadyFile(t *testing.T, server *Server, cookie *http.Cookie) string {
	t.Helper()
	adRequestExport(t, server, cookie)
	server.buildPendingExports()
	st := adStatus(t, server, cookie)
	url, _ := st["download_url"].(string)
	if st["status"] != "ready" || url == "" {
		t.Fatalf("file not ready after the job ran: %v", st)
	}
	return url
}

// =============================================================================
// Download my data
// =============================================================================

func TestAccountData_RequireSessionAndMethod(t *testing.T) {
	server := newTestServer(t)
	for _, c := range []struct {
		h      http.HandlerFunc
		method string
		path   string
	}{
		{server.handleAccountExport, "GET", "/api/account/export"},
		{server.handleAccountExport, "POST", "/api/account/export"},
		{server.handleAccountDelete, "GET", "/api/account/delete"},
		{server.handleAccountDelete, "POST", "/api/account/delete"},
	} {
		if rr := doRequest(c.h, c.method, c.path, map[string]interface{}{}, nil); rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a session: %d, want 401", c.method, c.path, rr.Code)
		}
	}
	cookie, _ := adShopper(t, server, "Alex")
	if rr := doRequest(server.handleAccountExport, "DELETE", "/api/account/export", nil, []*http.Cookie{cookie}); rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE /api/account/export: %d, want 405", rr.Code)
	}
	if rr := doRequest(server.handleAccountDelete, "PUT", "/api/account/delete", nil, []*http.Cookie{cookie}); rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT /api/account/delete: %d, want 405", rr.Code)
	}
	if rr := doRequest(server.handleAccountExportDownload, "POST", "/api/account/export/download?token=x", nil, nil); rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST download: %d, want 405", rr.Code)
	}
}

// The file holds the shopper's own data, in every section the brief names,
// and nothing of a housemate's or a brand's.
func TestAccountExport_FileHoldsOwnDataOnly(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	_, sam := adShopper(t, server, "Sam")
	adJoin(t, server, sam, alex)

	adExec(t, server, "INSERT INTO list_items (user_id, name, brand, quantity) VALUES (?, 'Oat milk', 'Oatly', 2)", alex)
	adExec(t, server, "INSERT INTO list_items (user_id, name) VALUES (?, 'Sourdough bread')", sam)
	var listID int
	if err := server.db.QueryRow("INSERT INTO saved_lists (user_id, name, store_name) VALUES (?, 'Weekly', 'Kroger') RETURNING id", alex).Scan(&listID); err != nil {
		t.Fatal(err)
	}
	adExec(t, server, "INSERT INTO saved_list_items (saved_list_id, name) VALUES (?, 'Eggs')", listID)
	deal := adHouseDeal(t, server, 80)
	adExec(t, server, "INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, 0, 'offered')", alex, deal)
	adAcceptedSwap(t, server, alex, deal, 80, "pending")
	// Brand data the shopper never saw: a decline that names a deal Penny
	// never offered, and an auction's losing bid.
	var unseen, outbid int
	server.db.QueryRow(`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents, status)
		VALUES ('Cheerios', 'Unreleased Crunch', 'Unreleased Crunch Oats', 90, 'paused') RETURNING id`).Scan(&unseen)
	server.db.QueryRow(`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents, status)
		VALUES ('Jif', 'Losing Bid Co', 'Losing Bid Spread', 70, 'active') RETURNING id`).Scan(&outbid)
	adExec(t, server, "INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, 0, 'declined')", alex, unseen)
	adExec(t, server, "INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, 0, 'outbid')", alex, outbid)
	// A decline of a deal Penny did offer is the shopper's own history.
	seen := adHouseDeal(t, server, 60)
	adExec(t, server, "INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, 0, 'offered')", alex, seen)
	adExec(t, server, "INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, 0, 'declined')", alex, seen)
	adExec(t, server, "INSERT INTO receipts (user_id, image_hash, store_name, total_cents) VALUES (?, 'h1', 'Kroger Main St', 1234)", alex)
	adExec(t, server, "UPDATE users SET venmo_username = 'alexm' WHERE id = ?", alex)
	adExec(t, server, "INSERT INTO payouts (user_id, amount_cents, venmo_username, status) VALUES (?, 425, 'alexm', 'paid')", alex)
	adExec(t, server, "INSERT INTO payouts (user_id, amount_cents, venmo_username, status) VALUES (?, 990, 'venmo-sam', 'paid')", sam)
	adExec(t, server, "INSERT INTO penny_learnings (scope, scope_id, key, value) VALUES ('user', ?, 'shop_day', 'Thursday')", alex)
	adExec(t, server, "INSERT INTO penny_learnings (scope, scope_id, key, value) VALUES ('user', ?, 'shop_day', 'Sunday-sam')", sam)
	adExec(t, server, "INSERT INTO brand_preferences (user_id, product_category, brand) VALUES (?, 'milk', 'Horizon')", alex)
	adExec(t, server, `INSERT INTO user_dietary_profiles (user_id, allergens) VALUES (?, '["shellfish"]'::jsonb)`, alex)
	adExec(t, server, `INSERT INTO user_dietary_profiles (user_id, allergens) VALUES (?, '["sesame-sam"]'::jsonb)`, sam)
	adExec(t, server, "UPDATE users SET penny_autotune = 0 WHERE id = ?", alex)

	first := adRequestExport(t, server, cookie)
	if first["status"] != "preparing" {
		t.Fatalf("POST answered %v, want preparing", first)
	}
	if st := adStatus(t, server, cookie); st["status"] != "preparing" {
		t.Fatalf("before the job runs the status is %v, want preparing", st)
	}
	if n := server.buildPendingExports(); n != 1 {
		t.Fatalf("job built %d files, want 1", n)
	}
	st := adStatus(t, server, cookie)
	url, _ := st["download_url"].(string)
	if st["status"] != "ready" || !strings.HasPrefix(url, "/api/account/export/download?token=") {
		t.Fatalf("after the job: %v", st)
	}

	// The link alone opens the file: no session.
	rr := doRequest(server.handleAccountExportDownload, "GET", url, nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("download: %d %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("content type %q", ct)
	}
	if cd := rr.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") {
		t.Errorf("content disposition %q, want an attachment", cd)
	}
	if cc := rr.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("cache control %q, want no-store", cc)
	}
	raw := rr.Body.String()
	var file struct {
		Profile struct {
			Name          string `json:"name"`
			Email         string `json:"email"`
			VenmoUsername string `json:"venmo_username"`
		} `json:"profile"`
		Settings struct {
			LearnFromMyChoices bool     `json:"learn_from_my_choices"`
			Allergies          []string `json:"allergies"`
		} `json:"settings"`
		ListItems []struct {
			Name     string `json:"name"`
			Brand    string `json:"brand"`
			Quantity int    `json:"quantity"`
		} `json:"list_items"`
		SavedLists []struct {
			Name  string `json:"name"`
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
		} `json:"saved_lists"`
		Swaps []struct {
			Action string `json:"action"`
			Brand  string `json:"brand"`
		} `json:"swaps"`
		Rebates []struct {
			AmountCents int    `json:"amount_cents"`
			Status      string `json:"status"`
		} `json:"rebates"`
		Payouts []struct {
			AmountCents   int    `json:"amount_cents"`
			Status        string `json:"status"`
			VenmoUsername string `json:"venmo_username"`
		} `json:"payouts"`
		Receipts []struct {
			Store      string `json:"store"`
			TotalCents int    `json:"total_cents"`
		} `json:"receipts"`
		LearnedFacts []struct {
			Fact  string `json:"fact"`
			Value string `json:"value"`
		} `json:"learned_facts"`
		BrandPreferences []struct {
			Category string `json:"category"`
			Brand    string `json:"brand"`
		} `json:"brand_preferences"`
	}
	if err := json.Unmarshal([]byte(raw), &file); err != nil {
		t.Fatalf("file is not JSON: %v\n%s", err, raw)
	}
	if file.Profile.Name != "Alex" || file.Profile.Email != "alex@example.com" || file.Profile.VenmoUsername != "alexm" {
		t.Errorf("profile %+v", file.Profile)
	}
	if file.Settings.LearnFromMyChoices || len(file.Settings.Allergies) != 1 || file.Settings.Allergies[0] != "shellfish" {
		t.Errorf("settings %+v", file.Settings)
	}
	if len(file.ListItems) != 1 || file.ListItems[0].Name != "Oat milk" || file.ListItems[0].Brand != "Oatly" || file.ListItems[0].Quantity != 2 {
		t.Errorf("list items %+v, want only Alex's oat milk", file.ListItems)
	}
	if len(file.SavedLists) != 1 || file.SavedLists[0].Name != "Weekly" || len(file.SavedLists[0].Items) != 1 || file.SavedLists[0].Items[0].Name != "Eggs" {
		t.Errorf("saved lists %+v", file.SavedLists)
	}
	if len(file.Swaps) != 4 || file.Swaps[0].Action != "offered" || file.Swaps[1].Action != "accepted" || file.Swaps[1].Brand != "Justin's" ||
		file.Swaps[2].Action != "offered" || file.Swaps[3].Action != "declined" {
		t.Errorf("swaps %+v", file.Swaps)
	}
	if len(file.Rebates) != 1 || file.Rebates[0].AmountCents != 80 || file.Rebates[0].Status != "pending" {
		t.Errorf("rebates %+v", file.Rebates)
	}
	if len(file.Payouts) != 1 || file.Payouts[0].AmountCents != 425 || file.Payouts[0].Status != "paid" || file.Payouts[0].VenmoUsername != "alexm" {
		t.Errorf("payouts %+v, want only Alex's", file.Payouts)
	}
	if len(file.Receipts) != 1 || file.Receipts[0].Store != "Kroger Main St" || file.Receipts[0].TotalCents != 1234 {
		t.Errorf("receipts %+v", file.Receipts)
	}
	if len(file.LearnedFacts) != 1 || file.LearnedFacts[0].Fact != "shop_day" || file.LearnedFacts[0].Value != "Thursday" {
		t.Errorf("learned facts %+v", file.LearnedFacts)
	}
	if len(file.BrandPreferences) != 1 || file.BrandPreferences[0].Brand != "Horizon" {
		t.Errorf("brand preferences %+v", file.BrandPreferences)
	}
	// Nothing of Sam's, no deal the shopper never saw, and no brand-side or
	// sign-in fields.
	for _, leak := range []string{"Sourdough", "sam@example.com", "Sunday-sam", "sesame-sam", "venmo-sam", sam,
		"Unreleased Crunch", "Losing Bid", "outbid", "budget", "brand_user_id", "clerk", "phone", "token"} {
		if strings.Contains(raw, leak) {
			t.Errorf("file contains %q:\n%s", leak, raw)
		}
	}
}

// Asking twice makes one file: the waiting or still-valid one is returned.
func TestAccountExport_Idempotent(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	adRequestExport(t, server, cookie)
	adRequestExport(t, server, cookie)
	if n := adCount(t, server, "SELECT COUNT(*) FROM account_exports WHERE user_id = ?", alex); n != 1 {
		t.Fatalf("%d export rows, want 1", n)
	}
	if n := server.buildPendingExports(); n != 1 {
		t.Fatalf("job built %d, want 1", n)
	}
	url := adStatus(t, server, cookie)["download_url"]
	again := adRequestExport(t, server, cookie)
	if again["status"] != "ready" || again["download_url"] != url {
		t.Errorf("a repeat request while the file is valid answered %v, want the same ready link %v", again, url)
	}
	if n := server.buildPendingExports(); n != 0 {
		t.Errorf("a repeat request built %d more files, want 0", n)
	}
}

// The link stops working when it expires; the next request makes a new file.
func TestAccountExport_LinkExpires(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	url := adReadyFile(t, server, cookie)
	if code, _ := adDownload(server, url); code != http.StatusOK {
		t.Fatalf("fresh link: %d", code)
	}
	var ttl float64
	if err := server.db.QueryRow("SELECT EXTRACT(EPOCH FROM expires_at - ready_at) FROM account_exports WHERE user_id = ?", alex).Scan(&ttl); err != nil {
		t.Fatal(err)
	}
	if time.Duration(ttl)*time.Second != accountExportTTL {
		t.Errorf("link lasts %vs, want %v", ttl, accountExportTTL)
	}

	adExec(t, server, "UPDATE account_exports SET expires_at = NOW() - INTERVAL '1 minute' WHERE user_id = ?", alex)
	if code, body := adDownload(server, url); code != http.StatusNotFound || strings.Contains(body, "Alex") {
		t.Errorf("expired link: %d %q, want 404 without the file", code, body)
	}
	if st := adStatus(t, server, cookie); st["status"] != "none" || st["download_url"] != nil {
		t.Errorf("status after expiry %v, want none", st)
	}
	if st := adRequestExport(t, server, cookie); st["status"] != "preparing" {
		t.Fatalf("a request after expiry answered %v, want preparing", st)
	}
	server.buildPendingExports()
	if fresh := adStatus(t, server, cookie)["download_url"]; fresh == url || fresh == nil {
		t.Errorf("new file reused the expired link %v", fresh)
	}

	// The hourly job clears expired files from storage.
	adExec(t, server, "UPDATE account_exports SET expires_at = NOW() - INTERVAL '1 minute' WHERE user_id = ?", alex)
	if n := server.clearExpiredExports(); n != 1 {
		t.Errorf("cleared %d expired files, want 1", n)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM account_exports WHERE user_id = ?", alex); n != 0 {
		t.Errorf("expired file still stored (%d rows)", n)
	}
}

func TestAccountExport_UnknownTokenIsNotFound(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := adShopper(t, server, "Alex")
	adReadyFile(t, server, cookie)
	for _, url := range []string{
		"/api/account/export/download",
		"/api/account/export/download?token=",
		"/api/account/export/download?token=deadbeef",
		"/api/account/export/download?token=%00",
	} {
		if code, body := adDownload(server, url); code != http.StatusNotFound || strings.Contains(body, "alex@example.com") {
			t.Errorf("%s: %d %q, want 404", url, code, body)
		}
	}
}

// The link is emailed only when SendGrid is configured, and at most once.
func TestAccountExport_EmailsLinkOnlyWithSendGrid(t *testing.T) {
	server := newTestServer(t)
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)
	cookie, _ := adShopper(t, server, "Alex")

	if st := adRequestExport(t, server, cookie); st["will_email"] == true {
		t.Errorf("without SendGrid the app promises an email: %v", st)
	}
	server.buildPendingExports()
	mu.Lock()
	sent := len(*calls)
	mu.Unlock()
	if sent != 0 {
		t.Fatalf("emailed %d times without a SendGrid key", sent)
	}

	server2 := newTestServer(t)
	server2.config.SendGridAPIKey = "SG.test-key"
	cookie2, _ := adShopper(t, server2, "Robin")
	if st := adRequestExport(t, server2, cookie2); st["will_email"] != true {
		t.Errorf("with SendGrid the status should say the link is emailed: %v", st)
	}
	server2.buildPendingExports()
	adRequestExport(t, server2, cookie2)
	server2.buildPendingExports()
	mu.Lock()
	defer mu.Unlock()
	if len(*calls) != 1 {
		t.Fatalf("emailed %d times, want exactly 1", len(*calls))
	}
	body := string((*calls)[0].body)
	token := strings.TrimPrefix(adStatus(t, server2, cookie2)["download_url"].(string), "/api/account/export/download?token=")
	if !strings.Contains(body, "robin@example.com") || !strings.Contains(body, server2.config.AppBaseURL+"/api/account/export/download?token="+token) {
		t.Errorf("email does not carry the address and the link: %s", body)
	}
}

func TestAccountExport_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := adShopper(t, server, "Alex")
	for i := 0; i < accountCallsPerHour; i++ {
		adRequestExport(t, server, cookie)
	}
	rr := doRequest(server.handleAccountExport, "POST", "/api/account/export", map[string]interface{}{}, []*http.Cookie{cookie})
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("request %d in an hour: %d, want 429", accountCallsPerHour+1, rr.Code)
	}
	// Reading the status is not limited.
	adStatus(t, server, cookie)
}

// =============================================================================
// Delete my account
// =============================================================================

func TestAccountDelete_NoticeCopy(t *testing.T) {
	for _, c := range []struct {
		available, coming int
		want              string
	}{
		{400, 80, "You have $4.00 to cash out. Do that first. Money still coming can't be paid after you delete. Your list and history are deleted within 30 days."},
		{1205, 0, "You have $12.05 to cash out. Do that first. Money still coming can't be paid after you delete. Your list and history are deleted within 30 days."},
		{0, 349, "Money still coming can't be paid after you delete. Your list and history are deleted within 30 days."},
		{0, 0, "Your list and history are deleted within 30 days."},
	} {
		if got := accountDeleteNotice(c.available, c.coming); got != c.want {
			t.Errorf("notice(%d, %d) = %q\nwant %q", c.available, c.coming, got, c.want)
		}
		if strings.ContainsAny(accountDeleteNotice(c.available, c.coming), "\u2014\u2013") {
			t.Errorf("notice has a dash: %q", accountDeleteNotice(c.available, c.coming))
		}
	}
}

// The alert's copy comes from the shopper's money as it stands. Asking, or a
// POST without the alert's token, changes nothing.
func TestAccountDelete_AlertCopyFromTheMoneyAsItStands(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	deal := adHouseDeal(t, server, 400)
	ev := adAcceptedSwap(t, server, alex, deal, 400, "pending")
	adProve(t, server, alex, deal, ev, time.Now().Add(-time.Hour))             // payable now: available
	adAcceptedSwap(t, server, alex, adHouseDeal(t, server, 80), 80, "pending") // no proof yet: coming
	adAcceptedSwap(t, server, alex, adHouseDeal(t, server, 99), 99, "paid")    // settled
	adAcceptedSwap(t, server, alex, adHouseDeal(t, server, 77), 77, "ended")   // worth nothing

	code, ask := adAsk(server, cookie)
	if code != http.StatusOK || ask["confirm"] == "" {
		t.Fatalf("ask: %d %v", code, ask)
	}
	if want := accountDeleteNotice(400, 80); ask["notice"] != want {
		t.Errorf("notice %q, want %q", ask["notice"], want)
	}
	if code, _ := adConfirm(server, cookie, ""); code != http.StatusBadRequest {
		t.Errorf("POST without confirm: %d, want 400", code)
	}
	if code, _ := adConfirm(server, cookie, "not-the-token"); code != http.StatusConflict {
		t.Errorf("POST with a wrong token: %d, want 409", code)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM account_deletions"); n != 0 {
		t.Errorf("an unconfirmed delete recorded %d requests", n)
	}
	if st := adStatus(t, server, cookie); st["status"] != "none" {
		t.Errorf("session should still work: %v", st)
	}

	cookie3, _ := adShopper(t, server, "Robin")
	if _, b := adAsk(server, cookie3); b["notice"] != accountDeleteNotice(0, 0) {
		t.Errorf("no money: %q", b["notice"])
	}
}

// The token confirms one alert for one account. Another account signed in on
// the same browser since, or money that changed since, gets 409 and keeps its
// account; asking again shows the new copy.
func TestAccountDelete_ConfirmHoldsOnlyForTheAlertShown(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	cookieR, robin := adShopper(t, server, "Robin")
	_, ask := adAsk(server, cookie)

	// Robin signed in on this browser after Alex opened the alert.
	if code, b := adConfirm(server, cookieR, ask["confirm"]); code != http.StatusConflict || b["error"] != "Something changed. Open Delete my account again." {
		t.Fatalf("another account confirming Alex's alert: %d %v, want 409", code, b)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM account_deletions WHERE user_id = ?", robin); n != 0 {
		t.Fatal("Robin's account was deleted by Alex's alert")
	}

	// Money became available after Alex looked.
	deal := adHouseDeal(t, server, 400)
	ev := adAcceptedSwap(t, server, alex, deal, 400, "pending")
	adProve(t, server, alex, deal, ev, time.Now().Add(-time.Hour))
	if code, _ := adConfirm(server, cookie, ask["confirm"]); code != http.StatusConflict {
		t.Fatalf("stale alert: %d, want 409", code)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM account_deletions WHERE user_id = ?", alex); n != 0 {
		t.Fatal("deleted on a stale alert")
	}
	_, fresh := adAsk(server, cookie)
	if fresh["notice"] != accountDeleteNotice(400, 0) {
		t.Errorf("fresh notice %q", fresh["notice"])
	}
	if code, _ := adConfirm(server, cookie, fresh["confirm"]); code != http.StatusOK {
		t.Errorf("confirming the fresh alert: %d, want 200", code)
	}
}

// Deleting signs the account out everywhere: every session, the Rally
// identity (a Clerk token no longer resolves) and the email address (inbound
// email no longer matches). A new Rally sign-in makes a new, empty account.
func TestAccountDelete_SignsOutEverywhere(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	tok, err := server.sessions.CreateSession(alex, "", "clerk")
	if err != nil {
		t.Fatal(err)
	}
	second := &http.Cookie{Name: "session", Value: tok}
	// Both sessions are live and cached before the delete, and a phone takes
	// household nudges.
	adStatus(t, server, cookie)
	adStatus(t, server, second)
	adExec(t, server, "INSERT INTO push_subscriptions (endpoint, user_id, p256dh, auth) VALUES ('https://push.example/alex', ?, 'k', 'a')", alex)

	_, ask := adAsk(server, cookie)
	rr := doRequest(server.handleAccountDelete, "POST", "/api/account/delete", map[string]interface{}{"confirm": ask["confirm"]}, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK || parseJSON(rr)["success"] != true {
		t.Fatalf("delete: %d %s", rr.Code, rr.Body.String())
	}
	if c := getSessionCookie(rr); c == nil || c.MaxAge >= 0 || c.Value != "" {
		t.Errorf("the delete did not clear the session cookie: %+v", c)
	}
	for i, c := range []*http.Cookie{cookie, second} {
		if rr := doRequest(server.handleAccountExport, "GET", "/api/account/export", nil, []*http.Cookie{c}); rr.Code != http.StatusUnauthorized {
			t.Errorf("session %d still works after the delete: %d", i, rr.Code)
		}
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM sessions WHERE user_id = ?", alex); n != 0 {
		t.Errorf("%d sessions left", n)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM auth_methods WHERE user_id = ?", alex); n != 0 {
		t.Errorf("%d auth methods left", n)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM push_subscriptions WHERE user_id = ?", alex); n != 0 {
		t.Errorf("the deleted account's phone still takes household nudges (%d subscriptions)", n)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM users WHERE id = ? AND clerk_user_id IS NULL AND email = '' AND referral_code IS NULL", alex); n != 1 {
		t.Errorf("Rally identity, email or referral code still attached")
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM users WHERE id = ? AND penny_autotune = 0", alex); n != 1 {
		t.Errorf("Learn from my choices still on for a deleted account")
	}
	if sess, err := server.resolveClerkSession(ClerkIdentity{ClerkUserID: "clerk_" + alex}); err != nil || sess != nil {
		t.Errorf("a Clerk token still reaches the deleted account: %+v %v", sess, err)
	}
	if _, matches, err := server.inboundEmailUser("alex@example.com"); err != nil || matches != 0 {
		t.Errorf("inbound email still matches the deleted account (%d, %v)", matches, err)
	}
	user, mappedBy, err := upsertClerkUser(server.db, ClerkIdentity{ClerkUserID: "clerk_" + alex, Email: "alex@example.com", Name: "Alex"})
	if err != nil || user.ID == alex || mappedBy != "" {
		t.Errorf("signing in again should make a new account: %+v %q %v", user, mappedBy, err)
	}
	var purgeIn float64
	if err := server.db.QueryRow("SELECT EXTRACT(EPOCH FROM purge_after - requested_at) FROM account_deletions WHERE user_id = ?", alex).Scan(&purgeIn); err != nil {
		t.Fatalf("no deletion request recorded: %v", err)
	}
	// Due an hour early, so the hourly job always purges within the 30 days
	// the alert and the policy promise.
	if time.Duration(purgeIn)*time.Second != accountPurgeDelay-accountPurgeEvery || accountPurgeDelay != 30*24*time.Hour || accountPurgeEvery != time.Hour {
		t.Errorf("purge due %vs after the request, want 30 days less the hourly job's interval", purgeIn)
	}
}

// A Rally sign-in that raced the delete can write a session after the
// delete's transaction removed the others. That session opens nothing.
func TestAccountDelete_SessionWrittenDuringTheDeleteOpensNothing(t *testing.T) {
	server := newTestServer(t)
	_, alex := adShopper(t, server, "Alex")
	adDeleteNow(t, server, alex)
	tok, err := server.sessions.CreateSession(alex, "", "clerk")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := server.sessions.GetSession(tok); ok {
		t.Error("a session of a deleted account still signs in")
	}
	rr := doRequest(server.handleAccountExport, "GET", "/api/account/export", nil, []*http.Cookie{{Name: "session", Value: tok}})
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("request with that session: %d, want 401", rr.Code)
	}
}

// The account leaves its household at once: housemates stop seeing its items
// and its invites stop working. A household left empty loses its name.
func TestAccountDelete_LeavesHousehold(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	_, sam := adShopper(t, server, "Sam")
	hid := adJoin(t, server, alex, sam)
	adExec(t, server, "UPDATE households SET name = 'Our list' WHERE id = ?", hid)
	adExec(t, server, "INSERT INTO list_items (user_id, name) VALUES (?, 'Oat milk')", alex)
	adExec(t, server, "INSERT INTO list_items (user_id, name) VALUES (?, 'Bread')", sam)
	adExec(t, server, "INSERT INTO invites (household_id, code, created_by, expires_at) VALUES (?, 'alexcode', ?, NOW() + INTERVAL '7 days')", hid, alex)
	adExec(t, server, "INSERT INTO penny_context_cache (user_id) VALUES (?)", sam)
	// Alex claimed Sam's milk and shared a saved list by link.
	adExec(t, server, "INSERT INTO list_items (user_id, name, claimed_by, claimed_at) VALUES (?, 'Milk', ?, NOW())", sam, alex)
	adExec(t, server, "INSERT INTO shared_links (code, user_id, expires_at) VALUES ('alexshare', ?, NOW() + INTERVAL '7 days')", alex)

	if code, body := adDelete(server, cookie); code != http.StatusOK {
		t.Fatalf("delete: %d %v", code, body)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM list_items WHERE claimed_by = ?", alex); n != 0 {
		t.Error("Sam still sees the deleted account's claim")
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM shared_links WHERE code = 'alexshare'"); n != 0 {
		t.Error("the deleted account's share link still opens")
	}
	ids, _ := getHouseholdUserIDs(server.db, sam)
	if len(ids) != 1 || ids[0] != sam {
		t.Errorf("Sam's household is %v, want only Sam", ids)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM users WHERE id = ? AND household_id IS NULL", alex); n != 1 {
		t.Error("deleted account still has a household")
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM household_members WHERE user_id = ?", alex); n != 0 {
		t.Error("deleted account is still a household member")
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM invites WHERE code = 'alexcode' AND expires_at > NOW()"); n != 0 {
		t.Error("the deleted account's invite still works")
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM penny_context_cache WHERE user_id = ?", sam); n != 0 {
		t.Error("Sam's cached context still carries the deleted account")
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM households WHERE id = ? AND name = 'Our list'", hid); n != 1 {
		t.Error("the household Sam still uses lost its name")
	}

	// Alone in a household: it is left empty, and nameless.
	cookieR, robin := adShopper(t, server, "Robin")
	rhid := getUserHouseholdID(server.db, robin)
	adExec(t, server, "UPDATE households SET name = 'Robin list' WHERE id = ?", rhid)
	if code, _ := adDelete(server, cookieR); code != http.StatusOK {
		t.Fatal(code)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM households WHERE id = ? AND name = ''", rhid); n != 1 {
		t.Error("an emptied household kept its name")
	}
}

// Rebates not yet paid end, so a deleted account is never paid, and brand
// money still held for them goes back to the brand. Money already on its way
// or paid is left as it is.
func TestAccountDelete_EndsUnpaidRebatesAndReleasesHolds(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	_, brandID := mlFundedBrand(t, server, "brand@ad.com", 5000)
	heldDeal := mlSkuDeal(t, server, brandID, 200, 10000)
	heldEv := adAcceptedSwap(t, server, alex, heldDeal, 200, "pending")
	tx, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := ledgerHoldAtAccept(tx, brandID, heldDeal, heldEv, 200, 7*24*time.Hour, false); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	before := mlBalance(t, server, brandID)

	house := adHouseDeal(t, server, 100)
	availableEv := adAcceptedSwap(t, server, alex, house, 100, "pending")
	adProve(t, server, alex, house, availableEv, time.Now().Add(-time.Hour))
	adAcceptedSwap(t, server, alex, adHouseDeal(t, server, 300), 300, "verified")
	adAcceptedSwap(t, server, alex, adHouseDeal(t, server, 349), 349, "pending_purchase")
	adAcceptedSwap(t, server, alex, adHouseDeal(t, server, 425), 425, "issued")
	adAcceptedSwap(t, server, alex, adHouseDeal(t, server, 500), 500, "paid")

	if code, body := adDelete(server, cookie); code != http.StatusOK {
		t.Fatalf("delete: %d %v", code, body)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE user_id = ? AND status = 'ended' AND ended_reason = 'account_deleted'", alex); n != 4 {
		t.Errorf("%d rebates ended, want the 4 unpaid ones", n)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE user_id = ? AND status IN ('issued', 'paid')", alex); n != 2 {
		t.Errorf("%d issued or paid rebates left, want 2 untouched", n)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM swap_rebates sr WHERE sr.user_id = ? AND "+payableRebateSQL, alex, rebateHoldCutoff()); n != 0 {
		t.Errorf("%d rebates of the deleted account are still payable", n)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'hold_release' AND amount_cents = 200", heldEv); n != 1 {
		t.Errorf("hold released %d times, want once", n)
	}
	if after := mlBalance(t, server, brandID); after != before+200 {
		t.Errorf("brand balance %d, want %d (the held 200 back)", after, before+200)
	}
	mlAssertBalanced(t, server, brandID)
}

// A repeat delete (a double tap that got past sign-in before the first one
// committed) records one request and changes nothing more. Once the delete is
// recorded, the account's session no longer signs in at all.
func TestAccountDelete_Idempotent(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	adDeleteNow(t, server, alex)
	var due string
	server.db.QueryRow("SELECT purge_after::text FROM account_deletions WHERE user_id = ?", alex).Scan(&due)
	// What the first delete ended stays as it is: a repeat does not run again,
	// whatever token it carries.
	adAcceptedSwap(t, server, alex, adHouseDeal(t, server, 100), 100, "pending")

	if err := server.deleteAccount(alex, "the alert the double tap saw"); err != nil {
		t.Fatalf("repeat delete: %v", err)
	}
	var dueAfter string
	server.db.QueryRow("SELECT purge_after::text FROM account_deletions WHERE user_id = ?", alex).Scan(&dueAfter)
	if n := adCount(t, server, "SELECT COUNT(*) FROM account_deletions WHERE user_id = ?", alex); n != 1 || dueAfter != due {
		t.Errorf("%d requests, purge %s (was %s): want one, unchanged", n, dueAfter, due)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE user_id = ? AND status = 'pending'", alex); n != 1 {
		t.Error("the repeat ran the delete's steps again")
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM sessions WHERE user_id = ?", alex); n != 0 {
		t.Errorf("repeat delete left %d sessions", n)
	}
	if code, _ := adDelete(server, cookie); code != http.StatusUnauthorized {
		t.Errorf("delete with the deleted account's session: %d, want 401", code)
	}
}

func TestAccountDelete_ConcurrentTapsDeleteOnce(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	_, sam := adShopper(t, server, "Sam")
	adJoin(t, server, alex, sam)
	codes := make([]int, 6)
	hammer(t, len(codes), func(i int) { codes[i], _ = adDelete(server, cookie) })
	ok := 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusUnauthorized:
		default:
			t.Errorf("concurrent delete answered %d", c)
		}
	}
	if ok == 0 {
		t.Error("no delete succeeded")
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM account_deletions WHERE user_id = ?", alex); n != 1 {
		t.Errorf("%d deletion requests, want 1", n)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM household_members WHERE user_id = ?", alex); n != 0 {
		t.Error("still a household member")
	}
}

// A file made before the delete stops downloading at once.
func TestAccountDelete_EndsTheDownloadLink(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	url := adReadyFile(t, server, cookie)
	if code, _ := adDelete(server, cookie); code != http.StatusOK {
		t.Fatal(code)
	}
	if code, body := adDownload(server, url); code != http.StatusNotFound || strings.Contains(body, "alex") {
		t.Errorf("download after delete: %d %q", code, body)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM account_exports WHERE user_id = ?", alex); n != 0 {
		t.Errorf("file still stored")
	}
}

func TestAccountDelete_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	for i := 0; i < accountCallsPerHour; i++ {
		if code, _ := adConfirm(server, cookie, "stale"); code != http.StatusConflict {
			t.Fatalf("POST %d: %d", i, code)
		}
	}
	if code, _ := adDelete(server, cookie); code != http.StatusTooManyRequests {
		t.Errorf("POST %d in an hour: %d, want 429", accountCallsPerHour+1, code)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM account_deletions WHERE user_id = ?", alex); n != 0 {
		t.Error("a refused call deleted the account")
	}
	// Asking for the alert is a read and is not limited.
	if code, _ := adAsk(server, cookie); code != http.StatusOK {
		t.Errorf("ask after the limit: %d, want 200", code)
	}
}

// Ending rebates moves brand money, so it waits while the money guards are down.
func TestAccountDelete_RefusedWhileMoneyGuardsDown(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	server.moneyIndexesMissing = []string{"idx_brand_transactions_event_type"}
	if code, _ := adDelete(server, cookie); code != http.StatusServiceUnavailable {
		t.Errorf("delete with money guards down: %d, want 503", code)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM account_deletions WHERE user_id = ?", alex); n != 0 {
		t.Error("recorded a deletion anyway")
	}
}

// =============================================================================
// The 30-day purge
// =============================================================================

// adFullAccount gives userID a row in every table that holds a shopper's
// data, plus money records, and returns the ids the purge must keep.
func adFullAccount(t *testing.T, server *Server, userID, otherID string) (keptReceipt, keptLine, acceptedEv int) {
	t.Helper()
	var item int
	if err := server.db.QueryRow("INSERT INTO list_items (user_id, name) VALUES (?, 'Oat milk') RETURNING id", userID).Scan(&item); err != nil {
		t.Fatal(err)
	}
	adExec(t, server, "INSERT INTO item_modifications (item_id, user_id, action) VALUES (?, ?, 'added')", item, userID)
	var otherItem int
	if err := server.db.QueryRow("INSERT INTO list_items (user_id, name, claimed_by, checked_by) VALUES (?, 'Bread', ?, ?) RETURNING id",
		otherID, userID, userID).Scan(&otherItem); err != nil {
		t.Fatal(err)
	}
	adExec(t, server, "INSERT INTO item_modifications (item_id, user_id, action) VALUES (?, ?, 'claimed')", otherItem, userID)
	var listID int
	if err := server.db.QueryRow("INSERT INTO saved_lists (user_id, name) VALUES (?, 'Weekly') RETURNING id", userID).Scan(&listID); err != nil {
		t.Fatal(err)
	}
	adExec(t, server, "INSERT INTO saved_list_items (saved_list_id, name) VALUES (?, 'Eggs')", listID)
	adExec(t, server, "INSERT INTO shared_links (code, user_id, expires_at) VALUES (?, ?, NOW() + INTERVAL '7 days')", "share-"+userID, userID)
	adExec(t, server, "INSERT INTO shopping_trips (user_id, household_id, trip_date) VALUES (?, ?, '2026-12-11')", userID, getUserHouseholdID(server.db, userID))
	adExec(t, server, "INSERT INTO brand_choices (user_id, product_category, brand) VALUES (?, 'milk', 'Horizon')", userID)
	adExec(t, server, "INSERT INTO brand_preferences (user_id, product_category, brand) VALUES (?, 'milk', 'Horizon')", userID)
	adExec(t, server, "INSERT INTO nps_responses (user_id, score, comment) VALUES (?, 9, 'love it')", userID)
	adExec(t, server, "INSERT INTO password_resets (user_id, token, expires_at) VALUES (?, ?, NOW())", userID, "pr-"+userID)
	adExec(t, server, "INSERT INTO profile_photos (user_id, photo_data) VALUES (?, '\\x00')", userID)
	adExec(t, server, "INSERT INTO inbound_emails (user_id, message_key) VALUES (?, 'm1')", userID)
	adExec(t, server, "INSERT INTO user_signals (user_id, signal) VALUES (?, 'item_added')", userID)
	adExec(t, server, "INSERT INTO penny_learnings (scope, scope_id, key, value) VALUES ('user', ?, 'shop_day', 'Thursday')", userID)
	adExec(t, server, "INSERT INTO learning_forgotten (user_id, fact) VALUES (?, 'brand:milk')", userID)
	adExec(t, server, "INSERT INTO penny_context_cache (user_id) VALUES (?)", userID)
	adExec(t, server, `INSERT INTO user_dietary_profiles (user_id, allergens) VALUES (?, '["shellfish"]'::jsonb)`, userID)
	adExec(t, server, "INSERT INTO department_order_events (user_id, department) VALUES (?, 'Dairy')", userID)
	adExec(t, server, "INSERT INTO user_swap_predictions (user_id) VALUES (?)", userID)
	adExec(t, server, "INSERT INTO churn_signals (user_id, signal_type, signal_value) VALUES (?, 'idle', 1)", userID)
	adExec(t, server, "INSERT INTO user_cohorts (user_id, cohort_week) VALUES (?, '2026-W50')", userID)
	adExec(t, server, "INSERT INTO savings_milestones (user_id, cents) VALUES (?, 500)", userID)
	adExec(t, server, "INSERT INTO user_activity_days (user_id, day) VALUES (?, CURRENT_DATE) ON CONFLICT DO NOTHING", userID)
	adExec(t, server, "INSERT INTO ab_events (test_name, user_id, variant, event) VALUES ('t', ?, 'control', 'seen')", userID)
	adExec(t, server, "INSERT INTO feedback_requests (user_id, body) VALUES (?, 'idea')", userID)
	adExec(t, server, "INSERT INTO bug_reports (user_id, description) VALUES (?, 'broken')", userID)
	adExec(t, server, "INSERT INTO account_merges (surviving_user, provider_linked, provider_id) VALUES (?, 'clerk', 'x')", userID)
	adExec(t, server, "INSERT INTO referrals (referrer_id, referred_id) VALUES (?, ?)", otherID, userID)
	adExec(t, server, "INSERT INTO receipt_uploads (user_id, pending_until) VALUES (?, NOW())", userID)
	adExec(t, server, "INSERT INTO receipts (user_id, image_hash) VALUES (?, 'unclaimed')", userID)
	adExec(t, server, "INSERT INTO redemptions (user_id, points, amount_cents) VALUES (?, 100, 1000)", userID)
	adExec(t, server, "INSERT INTO push_subscriptions (endpoint, user_id, p256dh, auth) VALUES (?, ?, 'k', 'a')", "https://push.example/"+userID, userID)
	adExec(t, server, "INSERT INTO household_nudges (kind, sender_id, recipient_id, sent_at) VALUES ('shopping', ?, ?, NOW())", userID, otherID)
	adExec(t, server, "INSERT INTO household_nudges (kind, sender_id, recipient_id, sent_at) VALUES ('shopping', ?, ?, NOW())", otherID, userID)
	adExec(t, server, "UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	adExec(t, server, "INSERT INTO payouts (user_id, amount_cents, venmo_username, status) VALUES (?, 425, 'alexm', 'paid')", userID)

	deal := adHouseDeal(t, server, 80)
	adExec(t, server, "INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, ?, 'offered')", userID, deal, item)
	adExec(t, server, "INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, ?, 'declined')", userID, adHouseDeal(t, server, 50), item)
	adExec(t, server, "INSERT INTO swap_suppressions (user_id, deal_id) VALUES (?, ?)", userID, deal)
	adExec(t, server, `INSERT INTO swap_propagations (deal_id, source_user_id, adopter_user_id, household_id, item_name, brand)
		VALUES (?, ?, ?, 1, 'Peanut Butter', 'Jif')`, deal, otherID, userID)
	acceptedEv = adAcceptedSwap(t, server, userID, deal, 80, "paid")
	keptReceipt = adProve(t, server, userID, deal, acceptedEv, time.Now().Add(-time.Hour))
	if err := server.db.QueryRow("SELECT line_item_id FROM swap_claims WHERE swap_event_id = ?", acceptedEv).Scan(&keptLine); err != nil {
		t.Fatal(err)
	}
	return keptReceipt, keptLine, acceptedEv
}

func TestAccountPurge_After30DaysKeepsOnlyMoneyRecords(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	_, sam := adShopper(t, server, "Sam")
	adExec(t, server, "UPDATE users SET name_source = 'manual', profile_photo = 'p.jpg', onboarding_flags = '{\"tour\":\"done\"}'::jsonb WHERE id = ?", alex)
	keptReceipt, keptLine, acceptedEv := adFullAccount(t, server, alex, sam)
	adExec(t, server, "INSERT INTO list_items (user_id, name) VALUES (?, 'Sam milk')", sam)
	adExec(t, server, "INSERT INTO penny_learnings (scope, scope_id, key, value) VALUES ('user', ?, 'shop_day', 'Sunday')", sam)
	// A receipt proved a swap that moved no money before the delete ended it
	// (or a receipt still being read proved it after): that proof goes too.
	unpaidDeal := adHouseDeal(t, server, 120)
	unpaidEv := adAcceptedSwap(t, server, alex, unpaidDeal, 120, "pending")
	unpaidReceipt := adProve(t, server, alex, unpaidDeal, unpaidEv, time.Now().Add(time.Hour))

	if code, body := adDelete(server, cookie); code != http.StatusOK {
		t.Fatalf("delete: %d %v", code, body)
	}
	// Not due yet: nothing is purged.
	if n := server.purgeDueAccounts(); n != 0 {
		t.Fatalf("purged %d accounts before their 30 days", n)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM list_items WHERE user_id = ?", alex); n != 1 {
		t.Fatalf("list purged early (%d items)", n)
	}

	adExec(t, server, "UPDATE account_deletions SET purge_after = NOW() - INTERVAL '1 minute' WHERE user_id = ?", alex)
	if n := server.purgeDueAccounts(); n != 1 {
		t.Fatalf("purged %d accounts, want 1", n)
	}

	// Every table that held Alex's own data is empty of it.
	for _, q := range []string{
		"SELECT COUNT(*) FROM list_items WHERE user_id = ?",
		"SELECT COUNT(*) FROM item_modifications WHERE user_id = ?",
		"SELECT COUNT(*) FROM saved_lists WHERE user_id = ?",
		"SELECT COUNT(*) FROM shared_links WHERE user_id = ?",
		"SELECT COUNT(*) FROM shopping_trips WHERE user_id = ?",
		"SELECT COUNT(*) FROM brand_choices WHERE user_id = ?",
		"SELECT COUNT(*) FROM brand_preferences WHERE user_id = ?",
		"SELECT COUNT(*) FROM nps_responses WHERE user_id = ?",
		"SELECT COUNT(*) FROM password_resets WHERE user_id = ?",
		"SELECT COUNT(*) FROM profile_photos WHERE user_id = ?",
		"SELECT COUNT(*) FROM inbound_emails WHERE user_id = ?",
		"SELECT COUNT(*) FROM user_signals WHERE user_id = ?",
		"SELECT COUNT(*) FROM penny_learnings WHERE scope = 'user' AND scope_id = ?",
		"SELECT COUNT(*) FROM learning_forgotten WHERE user_id = ?",
		"SELECT COUNT(*) FROM penny_context_cache WHERE user_id = ?",
		"SELECT COUNT(*) FROM user_dietary_profiles WHERE user_id = ?",
		"SELECT COUNT(*) FROM department_order_events WHERE user_id = ?",
		"SELECT COUNT(*) FROM user_swap_predictions WHERE user_id = ?",
		"SELECT COUNT(*) FROM churn_signals WHERE user_id = ?",
		"SELECT COUNT(*) FROM user_cohorts WHERE user_id = ?",
		"SELECT COUNT(*) FROM savings_milestones WHERE user_id = ?",
		"SELECT COUNT(*) FROM user_activity_days WHERE user_id = ?",
		"SELECT COUNT(*) FROM ab_events WHERE user_id = ?",
		"SELECT COUNT(*) FROM feedback_requests WHERE user_id = ?",
		"SELECT COUNT(*) FROM bug_reports WHERE user_id = ?",
		"SELECT COUNT(*) FROM account_merges WHERE surviving_user = ?",
		"SELECT COUNT(*) FROM referrals WHERE referred_id = ?",
		"SELECT COUNT(*) FROM receipt_uploads WHERE user_id = ?",
		"SELECT COUNT(*) FROM swap_suppressions WHERE user_id = ?",
		"SELECT COUNT(*) FROM swap_propagations WHERE adopter_user_id = ?",
		"SELECT COUNT(*) FROM push_subscriptions WHERE user_id = ?",
		"SELECT COUNT(*) FROM household_nudges WHERE sender_id = ? OR recipient_id = ?",
		"SELECT COUNT(*) FROM swap_events WHERE user_id = ? AND action <> 'accepted'",
		"SELECT COUNT(*) FROM receipts WHERE user_id = ? AND image_hash = 'unclaimed'",
		"SELECT COUNT(*) FROM sessions WHERE user_id = ?",
		"SELECT COUNT(*) FROM household_members WHERE user_id = ?",
		"SELECT COUNT(*) FROM list_items WHERE claimed_by = ? OR checked_by = ?",
	} {
		args := []interface{}{alex}
		if strings.Count(q, "?") == 2 {
			args = append(args, alex)
		}
		if n := adCount(t, server, q, args...); n != 0 {
			t.Errorf("%s: %d rows left", q, n)
		}
	}

	// The money records stay, pointing at a row that names no one.
	for _, c := range []struct {
		q    string
		args []interface{}
	}{
		{"SELECT COUNT(*) FROM swap_events WHERE id = ? AND action = 'accepted'", []interface{}{acceptedEv}},
		{"SELECT COUNT(*) FROM swap_rebates WHERE swap_event_id = ? AND status = 'paid'", []interface{}{acceptedEv}},
		{"SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ?", []interface{}{acceptedEv}},
		{"SELECT COUNT(*) FROM receipts WHERE id = ?", []interface{}{keptReceipt}},
		{"SELECT COUNT(*) FROM receipt_line_items WHERE id = ?", []interface{}{keptLine}},
		{"SELECT COUNT(*) FROM redemptions WHERE user_id = ?", []interface{}{alex}},
		{"SELECT COUNT(*) FROM payouts WHERE user_id = ? AND amount_cents = 425 AND venmo_username = ''", []interface{}{alex}},
	} {
		if n := adCount(t, server, c.q, c.args...); n != 1 {
			t.Errorf("%s: %d rows, want the money record kept", c.q, n)
		}
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM receipt_line_items WHERE receipt_id = ?", keptReceipt); n != 1 {
		t.Errorf("kept receipt still holds %d lines, want only the claimed one", n)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ?", unpaidEv); n != 0 {
		t.Error("kept the proof of a swap that moved no money")
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM receipts WHERE id = ?", unpaidReceipt); n != 0 {
		t.Error("kept the receipt of a swap that moved no money")
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE swap_event_id = ? AND status = 'ended'", unpaidEv); n != 1 {
		t.Error("the unpaid rebate's record should stay, ended")
	}
	if n := adCount(t, server, `SELECT COUNT(*) FROM users WHERE id = ? AND email = '' AND name = '' AND display_name = '' AND address = ''
		AND phone IS NULL AND clerk_user_id IS NULL AND referral_code IS NULL AND profile_photo = '' AND household_id IS NULL
		AND onboarding_flags = '{}'::jsonb AND last_cleared_items = '[]'::jsonb AND venmo_username = ''`, alex); n != 1 {
		t.Error("the users row still names the person")
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM account_deletions WHERE user_id = ? AND purged_at IS NOT NULL", alex); n != 1 {
		t.Error("purge not recorded")
	}

	// Sam's data is untouched; only Alex's marks on Sam's item are gone.
	if n := adCount(t, server, "SELECT COUNT(*) FROM list_items WHERE user_id = ?", sam); n != 2 {
		t.Errorf("Sam has %d items, want 2", n)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM penny_learnings WHERE scope_id = ?", sam); n != 1 {
		t.Error("Sam's learned fact was purged")
	}

	// The job runs again without finding anything.
	if n := server.purgeDueAccounts(); n != 0 {
		t.Errorf("second run purged %d", n)
	}
}

// A payout that fails after the delete puts its rebates back to their earlier
// status. Even then a deleted account is never payable.
func TestAccountDelete_RebateBackFromAFailedPayoutIsNeverPayable(t *testing.T) {
	server := newTestServer(t)
	_, alex := adShopper(t, server, "Alex")
	_, sam := adShopper(t, server, "Sam")
	adDeleteNow(t, server, alex)
	for _, id := range []string{alex, sam} {
		deal := adHouseDeal(t, server, 100)
		ev := adAcceptedSwap(t, server, id, deal, 100, "pending")
		adProve(t, server, id, deal, ev, time.Now().Add(-time.Hour))
	}
	payable := func(userID string) int {
		return adCount(t, server, "SELECT COUNT(*) FROM swap_rebates sr WHERE sr.user_id = ? AND "+payableRebateSQL, userID, rebateHoldCutoff())
	}
	if n := payable(alex); n != 0 {
		t.Errorf("a deleted account has %d payable rebates", n)
	}
	if n := payable(sam); n != 1 {
		t.Errorf("a live account's due rebate is not payable (%d)", n)
	}
}

// A payout that failed after the delete can put a rebate back to payable:
// the purge ends it again.
func TestAccountPurge_EndsRebatesThatCameBack(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	if code, _ := adDelete(server, cookie); code != http.StatusOK {
		t.Fatal(code)
	}
	adAcceptedSwap(t, server, alex, adHouseDeal(t, server, 100), 100, "pending")
	adExec(t, server, "UPDATE account_deletions SET purge_after = NOW() WHERE user_id = ?", alex)
	server.purgeDueAccounts()
	if n := adCount(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE user_id = ? AND status = 'ended'", alex); n != 1 {
		t.Errorf("rebate not ended at purge")
	}
}

// Earnings attachments the shopper uploaded are removed from disk, including
// one a later upload replaced; another shopper's file stays.
func TestAccountPurge_RemovesUploadedAttachments(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	_, sam := adShopper(t, server, "Sam")
	dir := earningsAttachmentsDir
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	rebateOf := func(userID string) int {
		ev := adAcceptedSwap(t, server, userID, adHouseDeal(t, server, 100), 100, "paid")
		return adCount(t, server, "SELECT id FROM swap_rebates WHERE swap_event_id = ?", ev)
	}
	mine, theirs := rebateOf(alex), rebateOf(sam)
	// The upload names each file rebate_<id>_<time>; the second replaced the first.
	first := filepath.Join(dir, fmt.Sprintf("rebate_%d_1.jpg", mine))
	second := filepath.Join(dir, fmt.Sprintf("rebate_%d_2.jpg", mine))
	other := filepath.Join(dir, fmt.Sprintf("rebate_%d_1.jpg", theirs))
	for _, p := range []string{first, second, other} {
		if err := os.WriteFile(p, []byte("jpeg"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, p := range []string{first, second, other} {
			os.Remove(p)
		}
		os.Remove(dir) // only when empty, as the upload tests leave it
		os.Remove("data")
	})
	adExec(t, server, "UPDATE swap_rebates SET attachment_path = ? WHERE id = ?", second, mine)

	if code, _ := adDelete(server, cookie); code != http.StatusOK {
		t.Fatal(code)
	}
	adExec(t, server, "UPDATE account_deletions SET purge_after = NOW() WHERE user_id = ?", alex)
	server.purgeDueAccounts()
	for _, p := range []string{first, second} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("uploaded attachment %s still on disk (%v)", p, err)
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another shopper's attachment was removed: %v", err)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE user_id = ? AND attachment_path <> ''", alex); n != 0 {
		t.Errorf("%d rebates still name an attachment", n)
	}
}

// Every column that holds a shopper's id is purged or kept on purpose, and
// every users column is emptied or kept on purpose. A table or column added
// later fails here until it is classified.
func TestAccountPurge_EveryUserColumnIsClassified(t *testing.T) {
	server := newTestServer(t)
	keptOnPurpose := map[string]string{
		"swap_rebates.user_id":         "money record: brand settlement and payouts",
		"redemptions.user_id":          "money record: a points payout",
		"swap_rebates.issued_by":       "the admin who paid it",
		"payouts.requested_by":         "who asked for the payout: the word shopper, or an admin",
		"payouts.sending_by":           "the admin sending it",
		"payouts.settled_by":           "the admin who recorded the transfer",
		"brand_deals.reviewed_by":      "the admin who reviewed a brand deal",
		"invites.used_by":              "another member's invite, which now points at the emptied row",
		"household_members.invited_by": "another member's row, which now points at the emptied row",
		"account_deletions.user_id":    "the deletion request itself",
	}
	rows, err := server.db.Query(`
		SELECT c.table_name, c.column_name FROM information_schema.columns c
		WHERE c.table_schema = current_schema() AND c.table_name <> 'users' AND c.data_type = 'text'
		  AND (c.column_name = 'user_id' OR c.column_name LIKE '%\_user\_id' OR c.column_name LIKE '%\_by')
		UNION
		SELECT cl.relname::text, a.attname::text FROM pg_constraint con
		JOIN pg_class cl ON cl.oid = con.conrelid
		JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = ANY (con.conkey)
		WHERE con.contype = 'f' AND con.confrelid = 'users'::regclass`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	target := regexp.MustCompile(`^(?:DELETE FROM|UPDATE)\s+(\w+)`)
	seen := 0
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			t.Fatal(err)
		}
		seen++
		key := table + "." + col
		if keptOnPurpose[key] != "" {
			continue
		}
		handled := false
		for _, stmt := range accountPurgeSQL {
			m := target.FindStringSubmatch(stmt)
			if m != nil && m[1] == table && regexp.MustCompile(`\b`+col+`\b`).MatchString(stmt) {
				handled = true
				break
			}
		}
		if !handled {
			t.Errorf("%s holds a shopper's id but the purge neither clears it nor keeps it on purpose: add it to accountPurgeSQL (and the export, if it is the shopper's data) or to keptOnPurpose with a reason", key)
		}
	}
	if seen < 30 {
		t.Fatalf("found only %d user columns: the catalog query is wrong", seen)
	}

	// Kept: the row's id and dates, counters and settings, none of which names
	// anyone. penny_autotune is switched off at the delete request.
	keepUsersCols := map[string]bool{
		"id": true, "created_at": true, "referral_points": true, "last_active": true, "login_count": true,
		"penny_brand_mode": true, "deal_accept_count": true, "deal_shown_count": true, "penny_slider": true,
		"penny_autotune": true, "penny_deals": true, "swap_credits_cents": true, "store_order_enabled": true,
		"daily_digest_enabled": true, "daily_digest_opted_in_at": true, "daily_digest_last_sent": true,
		"name_source": true,
	}
	cleared := map[string]bool{}
	for _, set := range accountTombstone {
		cleared[strings.TrimSpace(strings.SplitN(set, "=", 2)[0])] = true
	}
	cols, err := server.db.Query("SELECT column_name FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'users'")
	if err != nil {
		t.Fatal(err)
	}
	defer cols.Close()
	for cols.Next() {
		var col string
		cols.Scan(&col)
		if cleared[col] == keepUsersCols[col] {
			t.Errorf("users.%s must be either emptied by accountTombstone or kept on purpose (cleared=%v kept=%v)", col, cleared[col], keepUsersCols[col])
		}
	}
}

// =============================================================================
// Races with the delete (panel review)
// =============================================================================

// adSignedInBeforeTheDelete returns a session that signed in, and was cached,
// before userID's delete committed: what a request already past sign-in
// carries while the delete runs.
func adSignedInBeforeTheDelete(t *testing.T, server *Server, userID string, cookie *http.Cookie) *http.Cookie {
	t.Helper()
	if _, ok := server.sessions.GetSession(cookie.Value); !ok {
		t.Fatal("session not live before the delete")
	}
	adExec(t, server, "INSERT INTO account_deletions (user_id, purge_after) VALUES (?, NOW() + INTERVAL '30 days')", userID)
	return cookie
}

// A request that signed in just before the delete committed writes nothing
// after it: no file, no join, no accepted swap.
func TestAccountData_RequestsInFlightDuringTheDeleteWriteNothing(t *testing.T) {
	server := newTestServer(t)
	cookie, alex := adShopper(t, server, "Alex")
	_, sam := adShopper(t, server, "Sam")
	adExec(t, server, "INSERT INTO invites (household_id, code, created_by, expires_at) VALUES (?, 'samcode', ?, NOW() + INTERVAL '7 days')",
		getUserHouseholdID(server.db, sam), sam)
	stale := adSignedInBeforeTheDelete(t, server, alex, cookie)

	if st := adRequestExport(t, server, stale); st["status"] != "none" {
		t.Errorf("a file was made for a deleted account: %v", st)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM account_exports WHERE user_id = ?", alex); n != 0 {
		t.Errorf("%d export rows for a deleted account", n)
	}
	rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]string{"code": "samcode"}, []*http.Cookie{stale})
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("join by a deleted account: %d %s, want 401", rr.Code, rr.Body.String())
	}
	if ids, _ := getHouseholdUserIDs(server.db, sam); len(ids) != 1 {
		t.Errorf("the deleted account joined Sam's household: %v", ids)
	}

	_, brandID := mlFundedBrand(t, server, "brand@race.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 10000)
	shopper := reb10Shoppers(t, server, dealID, 1)[0]
	adSignedInBeforeTheDelete(t, server, shopper.id, shopper.cookies[0])
	if code, body := reb10Accept(server, dealID, shopper); code != http.StatusUnauthorized {
		t.Errorf("accept by a deleted account: %d %v, want 401", code, body)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM swap_events WHERE user_id = ? AND action = 'accepted'", shopper.id); n != 0 {
		t.Error("a deleted account accepted a swap")
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE brand_user_id = ? AND type = 'swap_fee'", brandID); n != 0 {
		t.Error("a brand was charged for a deleted account's accept")
	}
}

// A Rally sign-in that runs while the delete holds the account waits for it,
// then makes a new account: it never writes the email, auth method or a
// household back onto the deleted one.
func TestAccountDelete_RacingSignInMakesANewAccount(t *testing.T) {
	server := newTestServer(t)
	_, alex := adShopper(t, server, "Alex")
	// The delete holds Alex's row and has unbound the identity, not yet committed.
	tx, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("SELECT 1 FROM users WHERE id = ? FOR UPDATE", alex); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("UPDATE users SET clerk_user_id = NULL, email = '' WHERE id = ?", alex); err != nil {
		t.Fatal(err)
	}
	type result struct {
		user User
		err  error
	}
	done := make(chan result, 1)
	go func() {
		u, _, err := upsertClerkUser(server.db, ClerkIdentity{ClerkUserID: "clerk_" + alex, Email: "alex@example.com", Name: "Alex"})
		done <- result{u, err}
	}()
	// Wait until the sign-in is blocked on the delete's lock.
	deadline := time.Now().Add(10 * time.Second)
	for adCount(t, server, "SELECT COUNT(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the sign-in never waited for the delete's lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || r.user.ID == alex {
		t.Fatalf("racing sign-in: %+v %v, want a new account", r.user, r.err)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM users WHERE id = ? AND email = '' AND clerk_user_id IS NULL", alex); n != 1 {
		t.Error("the racing sign-in wrote its email or identity back onto the deleted account")
	}
}

// A session lookup that read the database before the sessions were revoked
// does not put the revoked session back in the cache.
func TestSessions_ALookupThatRacedTheRevokeIsNotCached(t *testing.T) {
	server := newTestServer(t)
	_, alex := adShopper(t, server, "Alex")
	store := server.sessions
	tok, err := store.CreateSession(alex, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	cached := func() bool {
		store.mu.RLock()
		defer store.mu.RUnlock()
		_, ok := store.cache[tok]
		return ok
	}
	readBefore := time.Now()
	store.DeleteUserSessions(alex)
	store.remember(tok, Session{UserID: alex}, readBefore)
	if cached() {
		t.Error("a lookup that read before the revoke cached the session")
	}
	store.remember(tok, Session{UserID: alex}, time.Now())
	if !cached() {
		t.Error("a lookup after the revoke should cache as usual")
	}
}

// One export or purge that fails is left for the next run; the others go on.
func TestAccountJobs_OneFailureDoesNotHoldUpTheRest(t *testing.T) {
	server := newTestServer(t)
	_, alex := adShopper(t, server, "Alex")
	_, sam := adShopper(t, server, "Sam")
	adExec(t, server, "INSERT INTO list_items (user_id, name) VALUES (?, 'Oat milk')", alex)
	adDeleteNow(t, server, alex)
	adDeleteNow(t, server, sam)
	adExec(t, server, "UPDATE account_deletions SET purge_after = NOW() - INTERVAL '2 hours' WHERE user_id = ?", alex)
	adExec(t, server, "UPDATE account_deletions SET purge_after = NOW() - INTERVAL '1 hour' WHERE user_id = ?", sam)
	// A table no purge statement knows holds on to Alex's item, so Alex's
	// purge fails, first in line.
	adExec(t, server, "CREATE TABLE ad_purge_blocker (item_id INTEGER REFERENCES list_items(id))")
	adExec(t, server, "INSERT INTO ad_purge_blocker SELECT id FROM list_items WHERE user_id = ?", alex)
	if n := server.purgeDueAccounts(); n != 1 {
		t.Fatalf("purged %d, want Sam's 1 despite Alex's failure", n)
	}
	if n := adCount(t, server, "SELECT COUNT(*) FROM account_deletions WHERE user_id = ? AND purged_at IS NULL", alex); n != 1 {
		t.Error("Alex's failed purge was marked done")
	}
	adExec(t, server, "DROP TABLE ad_purge_blocker")
	if n := server.purgeDueAccounts(); n != 1 {
		t.Errorf("the retry purged %d, want Alex's 1", n)
	}

	cookieR, robin := adShopper(t, server, "Robin")
	cookieK, kim := adShopper(t, server, "Kim")
	adRequestExport(t, server, cookieR)
	adRequestExport(t, server, cookieK)
	adExec(t, server, "UPDATE account_exports SET requested_at = NOW() - INTERVAL '1 minute' WHERE user_id = ?", robin)
	// Another instance holds Robin's file, first in line.
	tx, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("SELECT 1 FROM account_exports WHERE user_id = ? FOR UPDATE", robin); err != nil {
		t.Fatal(err)
	}
	if n := server.buildPendingExports(); n != 1 {
		t.Errorf("built %d files while one was held, want Kim's 1", n)
	}
	if st := adStatus(t, server, cookieK); st["status"] != "ready" {
		t.Errorf("Kim's file waited behind Robin's: %v", st)
	}
	tx.Rollback()
	if n := server.buildPendingExports(); n != 1 {
		t.Errorf("built %d after the hold ended, want Robin's 1", n)
	}
	_ = kim
}

// The daily churn and cohort jobs write nothing about an account that asked
// to be deleted, so they never undo the purge.
func TestMetrics_NoChurnOrCohortRowsForDeletedAccounts(t *testing.T) {
	server := newTestServer(t)
	_, alex := adShopper(t, server, "Alex")
	_, sam := adShopper(t, server, "Sam")
	adDeleteNow(t, server, alex)
	server.processChurnSignals()
	server.processUserCohorts()
	for _, table := range []string{"churn_signals", "user_cohorts"} {
		if n := adCount(t, server, "SELECT COUNT(*) FROM "+table+" WHERE user_id = ?", alex); n != 0 {
			t.Errorf("%s has %d rows for the deleted account", table, n)
		}
		if n := adCount(t, server, "SELECT COUNT(*) FROM "+table+" WHERE user_id = ?", sam); n == 0 {
			t.Errorf("%s has no rows for a live account: the job did not run", table)
		}
	}
}
