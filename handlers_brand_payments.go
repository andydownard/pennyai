package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// stripeHTTPClient makes the Stripe Checkout call. The timeout keeps a stalled
// Stripe from holding the deposit request open forever. It sends through the
// same transport as http.DefaultClient (see defaultClientTransport), so the
// call behaves as before apart from the timeout.
var stripeHTTPClient = &http.Client{Timeout: 15 * time.Second, Transport: defaultClientTransport{}}

// =============================================================================
// BRAND TRANSACTIONS
// =============================================================================

func (s *Server) handleBrandTransactions(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	bs, ok := s.requireBrandSession(w, r)
	if !ok {
		return
	}

	rows, err := s.db.Query(`
		SELECT id, type, amount_cents, description, COALESCE(stripe_id, ''), created_at
		FROM brand_transactions WHERE brand_user_id = ?
		ORDER BY created_at DESC LIMIT 100`, bs.BrandUserID)
	if err != nil {
		dbError(w, err, "Failed to load transactions")
		return
	}
	defer rows.Close()

	type txn struct {
		ID          int    `json:"id"`
		Type        string `json:"type"`
		AmountCents int    `json:"amount_cents"`
		Description string `json:"description"`
		StripeID    string `json:"stripe_id,omitempty"`
		CreatedAt   string `json:"created_at"`
	}
	txns := []txn{}
	for rows.Next() {
		var t txn
		rows.Scan(&t.ID, &t.Type, &t.AmountCents, &t.Description, &t.StripeID, &t.CreatedAt)
		txns = append(txns, t)
	}

	writeJSON(w, http.StatusOK, txns)
}

// =============================================================================
// CSV EXPORT (M9)
// =============================================================================

func (s *Server) handleBrandExport(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	bs, ok := s.requireBrandSession(w, r)
	if !ok {
		return
	}

	exportType := r.URL.Query().Get("type")
	if exportType == "" {
		exportType = "swaps"
	}

	// Optional deal_id narrows the swaps export to one deal. Validated before
	// the CSV headers are set so a bad value answers JSON.
	var dealFilter int
	hasDealFilter := false
	if raw := r.URL.Query().Get("deal_id"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid deal_id"})
			return
		}
		dealFilter, hasDealFilter = n, true
	}

	if exportType != "swaps" && exportType != "transactions" && exportType != "deals" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid export type. Use: swaps, transactions, deals"})
		return
	}

	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s_export_%s.csv", exportType, time.Now().Format("2006-01-02")))

	// encoding/csv quotes every field that needs it. csvSafe also defuses
	// brand-typed text a spreadsheet would run as a formula.
	cw := csv.NewWriter(w)
	defer cw.Flush()

	switch exportType {
	case "swaps":
		// No per-shopper identifier and no small groups: one row per day,
		// deal and action, only when at least minAggregateShoppers different
		// shoppers are in it.
		cw.Write([]string{"date", "deal_id", "competitor_product", "offer_product", "action", "events", "shoppers"})
		query := `
			SELECT TO_CHAR(se.created_at, 'YYYY-MM-DD') AS day, se.deal_id, COALESCE(bd.competitor_product,''),
				   COALESCE(bd.offer_product,''), se.action, COUNT(*), COUNT(DISTINCT se.user_id)
			FROM swap_events se
			JOIN brand_deals bd ON se.deal_id = bd.id
			WHERE bd.brand_user_id = ?`
		args := []interface{}{bs.BrandUserID}
		if hasDealFilter {
			query += ` AND se.deal_id = ?`
			args = append(args, dealFilter)
		}
		query += ` GROUP BY day, se.deal_id, bd.competitor_product, bd.offer_product, se.action
			HAVING COUNT(DISTINCT se.user_id) >= ?
			ORDER BY day DESC, se.deal_id, se.action`
		args = append(args, minAggregateShoppers)
		rows, err := s.db.Query(query, args...)
		if err != nil {
			log.Printf("[export] swaps query failed: %v", err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var date, comp, offer, action string
			var dealID, events, shoppers int
			if rows.Scan(&date, &dealID, &comp, &offer, &action, &events, &shoppers) != nil {
				continue
			}
			cw.Write([]string{date, strconv.Itoa(dealID), csvSafe(comp), csvSafe(offer), action, strconv.Itoa(events), strconv.Itoa(shoppers)})
		}

	case "transactions":
		cw.Write([]string{"date", "type", "amount_cents", "description", "stripe_id"})
		rows, err := s.db.Query(`
			SELECT COALESCE(created_at,''), type, amount_cents, COALESCE(description,''), COALESCE(stripe_id,'')
			FROM brand_transactions WHERE brand_user_id = ?
			ORDER BY created_at DESC`, bs.BrandUserID)
		if err != nil {
			log.Printf("[export] transactions query failed: %v", err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var date, txType, desc, stripeID string
			var amount int
			if rows.Scan(&date, &txType, &amount, &desc, &stripeID) != nil {
				continue
			}
			cw.Write([]string{date, txType, strconv.Itoa(amount), csvSafe(desc), stripeID})
		}

	case "deals":
		cw.Write([]string{"id", "competitor_product", "offer_brand", "offer_product", "discount_cents", "budget_cents", "spent_cents", "status", "deal_type", "created_at"})
		rows, err := s.db.Query(`
			SELECT id, COALESCE(competitor_product,''), COALESCE(offer_brand,''), COALESCE(offer_product,''),
				   discount_cents, total_budget_cents, budget_spent_cents, status,
				   COALESCE(deal_type,'sku_swap'), COALESCE(created_at,'')
			FROM brand_deals WHERE brand_user_id = ? AND status != 'deleted'
			ORDER BY created_at DESC`, bs.BrandUserID)
		if err != nil {
			log.Printf("[export] deals query failed: %v", err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var comp, brand, offer, status, dealType, created string
			var id, discount, budget, spent int
			if rows.Scan(&id, &comp, &brand, &offer, &discount, &budget, &spent, &status, &dealType, &created) != nil {
				continue
			}
			cw.Write([]string{strconv.Itoa(id), csvSafe(comp), csvSafe(brand), csvSafe(offer),
				strconv.Itoa(discount), strconv.Itoa(budget), strconv.Itoa(spent), status, dealType, created})
		}
	}
}

// minAggregateShoppers is the smallest group of shoppers a brand may see a
// count for. Smaller groups are left out, so no row describes one person.
const minAggregateShoppers = 5

// shownCount is a count a brand may see: nil (JSON null, "Fewer than 5" in
// the portal) when it is above zero with fewer than minAggregateShoppers
// different shoppers behind it. Zero describes no one and is shown.
func shownCount(count, shoppers int) *int {
	if count > 0 && shoppers < minAggregateShoppers {
		return nil
	}
	return &count
}

// shownPercent is part over whole as a whole percent (0 when whole is 0), and
// nil when either count is withheld, since it would reveal it.
func shownPercent(part, whole *int) *int {
	if part == nil || whole == nil {
		return nil
	}
	pct := 0
	if *whole > 0 {
		pct = *part * 100 / *whole
	}
	return &pct
}

// minIntelBrands is the fewest other brands whose deals category intel must
// pool before it shows any total.
const minIntelBrands = 2

// csvSafe prefixes a field a spreadsheet would read as a formula with a
// single quote.
func csvSafe(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

// =============================================================================
// STRIPE DEPOSIT (M5)
// =============================================================================

// brandDepositLimiter caps deposit attempts per brand user, so no brand can
// hammer Stripe Checkout (or, in TEST_MODE, the direct credit). Keyed by
// server and brand user so separate Server instances never share a bucket.
var brandDepositLimiter sync.Map

type brandDepositKey struct {
	srv         *Server
	brandUserID string
}

const (
	brandDepositWindow = 10 * time.Minute
	brandDepositMax    = 10
)

// creditTestDeposit is the TEST_MODE-only deposit: the balance and its ledger
// row move in one transaction or not at all. Upsert, so a brand with no
// balance row yet is still credited.
func (s *Server) creditTestDeposit(brandUserID string, amountCents int) error {
	return s.creditTestDepositToDeal(brandUserID, amountCents, 0)
}

// creditTestDepositToDeal is creditTestDeposit attributed to dealID (0: none).
func (s *Server) creditTestDepositToDeal(brandUserID string, amountCents, dealID int) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback()
	if id, err := strconv.Atoi(brandUserID); err == nil {
		if err := lockBrandLedger(tx, id); err != nil {
			return err
		}
	}

	res, err := tx.Exec(`INSERT INTO brand_balance (brand_user_id, balance_cents, last_deposit_at)
		VALUES (?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT (brand_user_id) DO UPDATE SET
			balance_cents = brand_balance.balance_cents + ?,
			last_deposit_at = CURRENT_TIMESTAMP`,
		brandUserID, amountCents, amountCents)
	if err != nil {
		return fmt.Errorf("crediting balance: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("balance credit affected %d rows (err %v), want 1", n, err)
	}
	if _, err := tx.Exec(`INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description, stripe_id, deal_id)
		VALUES (?, 'deposit', ?, 'Balance deposit (test)', '', NULLIF(?, 0))`, brandUserID, amountCents, dealID); err != nil {
		return fmt.Errorf("recording ledger row: %w", err)
	}
	if id, err := strconv.Atoi(brandUserID); err == nil {
		if err := markFundedRebates(tx, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing deposit: %w", err)
	}
	return nil
}

func (s *Server) handleBrandDeposit(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	bs, ok := s.requireBrandSession(w, r)
	if !ok {
		return
	}
	if !s.moneyGuardsOK(w) {
		return
	}
	if checkRateLimitBucket(&brandDepositLimiter, brandDepositKey{s, bs.BrandUserID}, brandDepositWindow, brandDepositMax) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many deposit attempts. Try again later."})
		return
	}

	var req struct {
		AmountCents    int    `json:"amount_cents"`
		DealID         int    `json:"deal_id"`         // optional: the deal this deposit funds (statement attribution)
		IdempotencyKey string `json:"idempotency_key"` // the Idempotency-Key header wins; one is required
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	// One deposit per brand and key (required below): a replayed request gets
	// the same Checkout session, or in TEST_MODE credits once.
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idemKey == "" {
		idemKey = strings.TrimSpace(req.IdempotencyKey)
	}
	if len(idemKey) > 200 {
		writeBadRequest(w, "Idempotency key is too long")
		return
	}
	if req.DealID != 0 && !s.brandOwnsDeal(bs.BrandUserID, req.DealID) {
		writeNotFound(w, "Deal not found")
		return
	}

	if req.AmountCents < 5000 { // $50 minimum
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Minimum deposit is $50.00"})
		return
	}

	// If Stripe is configured, create a Checkout Session (redirect flow).
	// Otherwise, fall back to direct credit (dev/test mode).
	if s.config.StripeSecretKey != "" {
		if idemKey == "" {
			writeBadRequest(w, "Idempotency-Key is required")
			return
		}
		// Claim the key first. A replay of the same amount for the same deal
		// returns the session already made; a replay while the first is still
		// talking to Stripe, or for another amount or deal, is a conflict.
		res, err := s.db.Exec(`INSERT INTO brand_deposit_requests (brand_user_id, idem_key, amount_cents, deal_id)
			VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`, bs.BrandUserID, idemKey, req.AmountCents, req.DealID)
		if err != nil {
			dbError(w, err, "Failed to start deposit")
			return
		}
		if n, _ := res.RowsAffected(); n != 1 {
			var url string
			var amount, dealID int
			s.db.QueryRow("SELECT checkout_url, amount_cents, deal_id FROM brand_deposit_requests WHERE brand_user_id = ? AND idem_key = ?",
				bs.BrandUserID, idemKey).Scan(&url, &amount, &dealID)
			if url == "" || amount != req.AmountCents || dealID != req.DealID {
				writeConflict(w, "This deposit is already in progress.")
				return
			}
			writeJSON(w, http.StatusOK, map[string]interface{}{"checkout_url": url})
			return
		}
		released := false
		release := func() {
			if !released {
				released = true
				s.db.Exec("DELETE FROM brand_deposit_requests WHERE brand_user_id = ? AND idem_key = ? AND checkout_url = ''", bs.BrandUserID, idemKey)
			}
		}
		// Stripe returns to the brand portal, served at {APP_BASE_URL}/brand/
		// (FIX_LIST 42). The Origin header is not trusted for this.
		baseURL := s.brandPortalURL()
		form := buildDepositCheckoutForm(bs.BrandUserID, req.AmountCents, baseURL, req.DealID, idemKey)

		httpReq, _ := http.NewRequest("POST", "https://api.stripe.com/v1/checkout/sessions", strings.NewReader(form.Encode()))
		httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		httpReq.Header.Set("Idempotency-Key", "groflo-deposit-"+bs.BrandUserID+"-"+idemKey)
		httpReq.SetBasicAuth(s.config.StripeSecretKey, "")

		resp, err := stripeHTTPClient.Do(httpReq)
		if err != nil {
			release()
			log.Printf("[stripe] checkout session request failed: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Payment service unavailable"})
			return
		}
		defer resp.Body.Close()

		var session struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&session); err != nil || session.URL == "" {
			release()
			log.Printf("[stripe] failed to parse checkout session response (status %d): %v", resp.StatusCode, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Payment service error"})
			return
		}

		// A session whose URL is not stored could not be replayed: release the
		// claim and let the brand retry (Stripe's own key returns this session).
		if _, err := s.db.Exec("UPDATE brand_deposit_requests SET checkout_url = ? WHERE brand_user_id = ? AND idem_key = ?", session.URL, bs.BrandUserID, idemKey); err != nil {
			release()
			log.Printf("[stripe] storing checkout session %s for brand user %s failed: %v", session.ID, bs.BrandUserID, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to start deposit. Try again."})
			return
		}
		log.Printf("[brand-portal] created Stripe checkout session %s for brand user %s (%d cents)", session.ID, bs.BrandUserID, req.AmountCents)
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"checkout_url": session.URL,
		})
		return
	}

	// Without Stripe, nothing is credited outside TEST_MODE (which validateConfig
	// refuses on Railway): a free credit would let any brand mint balance.
	if !s.config.TestMode {
		log.Printf("[stripe] deposit refused: STRIPE_SECRET_KEY not set")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Payments are not available yet"})
		return
	}

	// Test-only fallback: credit directly, balance and ledger in one
	// transaction. The key is the deposit's unique id, so a replay credits
	// nothing more.
	if idemKey == "" {
		writeBadRequest(w, "Idempotency-Key is required")
		return
	}
	if err := s.creditBrandDeposit(bs.BrandUserID, "test:"+bs.BrandUserID+":"+idemKey, req.AmountCents, req.DealID); err != nil {
		log.Printf("[brand-portal] test deposit for brand user %s failed: %v", bs.BrandUserID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process deposit"})
		return
	}
	log.Printf("[brand-portal] brand user %s deposited %d cents (test mode)", bs.BrandUserID, req.AmountCents)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"message":      "Deposit processed",
		"amount_cents": req.AmountCents,
	})
}

// handleBrandDepositStatus is GET /brand/deposit-status?key=K: whether the
// signed-in brand's deposit attempt K has been credited (Stripe's webhook
// marks it), so the portal says "Payment received" only for that deposit.
// Another brand's attempt is not found.
func (s *Server) handleBrandDepositStatus(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	bs, ok := s.requireBrandSession(w, r)
	if !ok {
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	if key == "" || len(key) > 200 {
		writeBadRequest(w, "key is required")
		return
	}
	var amount, dealID int
	var credited bool
	if err := s.db.QueryRow(`SELECT amount_cents, deal_id, credited_at IS NOT NULL FROM brand_deposit_requests
		WHERE brand_user_id = ? AND idem_key = ?`, bs.BrandUserID, key).Scan(&amount, &dealID, &credited); err != nil {
		writeNotFound(w, "Deposit not found")
		return
	}
	status := "pending"
	if credited {
		status = "credited"
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"status": status, "amount_cents": amount, "deal_id": dealID})
}

// =============================================================================
// STRIPE WEBHOOK (M5)
// =============================================================================

func (s *Server) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	// Deposits are refused (Stripe retries) while the money indexes are missing.
	if !s.moneyGuardsOK(w) {
		return
	}

	// Fail closed: without a webhook secret no event can be verified, so none
	// is accepted. Only TEST_MODE (refused on Railway) takes unsigned events.
	if s.config.StripeWebhookSecret == "" && !s.config.TestMode {
		log.Printf("[stripe] webhook refused: STRIPE_WEBHOOK_SECRET not set")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Payments are not configured"})
		return
	}

	// Read raw body
	r.Body = http.MaxBytesReader(w, r.Body, 1*1024*1024)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Failed to read body"})
		return
	}

	// Verify Stripe signature if webhook secret is configured
	if s.config.StripeWebhookSecret != "" {
		sig := r.Header.Get("Stripe-Signature")
		if !verifyStripeSignature(body, sig, s.config.StripeWebhookSecret) {
			log.Printf("[stripe] webhook signature verification failed")
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid signature"})
			return
		}
	} else {
		log.Printf("[stripe] TEST_MODE: webhook accepted without signature verification")
	}

	// Parse the event
	var event struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &event); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid payload"})
		return
	}

	switch event.Type {
	case "payment_intent.succeeded":
		// Parse payment intent and credit brand balance
		var pi struct {
			Object struct {
				ID       string `json:"id"`
				Amount   int    `json:"amount"`
				Metadata struct {
					BrandUserID string `json:"brand_user_id"`
					Source      string `json:"source"`
					DealID      string `json:"deal_id"`
					DepositKey  string `json:"deposit_key"`
				} `json:"metadata"`
			} `json:"object"`
		}
		if err := json.Unmarshal(event.Data, &pi); err != nil {
			log.Printf("[stripe] failed to parse payment_intent: %v", err)
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid payload"})
			return
		}

		brandUserID := pi.Object.Metadata.BrandUserID
		if brandUserID == "" {
			log.Printf("[stripe] payment_intent missing brand_user_id metadata")
			w.WriteHeader(http.StatusOK) // Acknowledge to prevent retries
			return
		}
		// Only deposits Groflo started (buildDepositCheckoutForm sets
		// source=pennyai) credit a brand; anything else on the account is ignored.
		if pi.Object.Metadata.Source != "pennyai" {
			log.Printf("[stripe] payment_intent %s has source %q, not pennyai; not crediting", pi.Object.ID, pi.Object.Metadata.Source)
			w.WriteHeader(http.StatusOK) // Acknowledge to prevent retries
			return
		}

		// A deal id is kept only when the deal is this brand's.
		dealID, _ := strconv.Atoi(pi.Object.Metadata.DealID)
		if dealID != 0 && !s.brandOwnsDeal(brandUserID, dealID) {
			dealID = 0
		}
		if err := s.creditBrandDeposit(brandUserID, pi.Object.ID, pi.Object.Amount, dealID); err != nil {
			// Tell Stripe to retry: nothing was committed.
			log.Printf("[stripe] crediting payment_intent %s failed: %v", pi.Object.ID, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not record deposit"})
			return
		}
		// Mark the portal's attempt credited (GET /brand/deposit-status). The
		// credit above is idempotent, so a retry after a failure here lands it.
		if key := pi.Object.Metadata.DepositKey; key != "" {
			if _, err := s.db.Exec(`UPDATE brand_deposit_requests SET credited_at = COALESCE(credited_at, NOW())
				WHERE brand_user_id = ? AND idem_key = ?`, brandUserID, key); err != nil {
				log.Printf("[stripe] marking deposit attempt credited for payment_intent %s failed: %v", pi.Object.ID, err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not record deposit"})
				return
			}
		}

	case "charge.refunded", "charge.dispute.created":
		// A card refund (a Charge; amount_refunded is its total so far) or a
		// chargeback (a Dispute) of a deposit takes that money back.
		var ev struct {
			Object struct {
				ID             string `json:"id"`
				PaymentIntent  string `json:"payment_intent"`
				Amount         int    `json:"amount"`
				AmountRefunded int    `json:"amount_refunded"`
			} `json:"object"`
		}
		if err := json.Unmarshal(event.Data, &ev); err != nil {
			log.Printf("[stripe] failed to parse %s: %v", event.Type, err)
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid payload"})
			return
		}
		o := ev.Object
		var err error
		if event.Type == "charge.refunded" {
			err = s.reverseBrandDeposit(o.PaymentIntent, "refund", "", o.AmountRefunded)
		} else {
			err = s.reverseBrandDeposit(o.PaymentIntent, "dispute", o.ID, o.Amount)
		}
		if err != nil {
			// Tell Stripe to retry: nothing was committed.
			log.Printf("[stripe] reversing payment_intent %s failed: %v", o.PaymentIntent, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not record refund"})
			return
		}
	}

	w.WriteHeader(http.StatusOK)
}

// buildDepositCheckoutForm builds the form body for a brand deposit Stripe
// Checkout Session. Extracted so the encoded body — in particular the required
// metadata — is testable without calling Stripe.
//
// CLAUDE.md Revenue Rules: Stripe metadata MUST include source: "pennyai" on all
// charges. Without it, attribution is broken for every deposit.
//
// attempt is the deposit's idempotency key: the payment carries it
// (deposit_key) so the webhook can mark that attempt credited, and Checkout
// returns with it so the portal can wait for that deposit (deposit-status).
func buildDepositCheckoutForm(brandUserID string, amountCents int, baseURL string, dealID int, attempt string) url.Values {
	form := url.Values{}
	form.Set("mode", "payment")
	form.Set("line_items[0][price_data][currency]", "usd")
	form.Set("line_items[0][price_data][product_data][name]", "Groflo Brand Account Deposit")
	form.Set("line_items[0][price_data][unit_amount]", strconv.Itoa(amountCents))
	form.Set("line_items[0][quantity]", "1")
	form.Set("payment_intent_data[metadata][brand_user_id]", brandUserID)
	form.Set("payment_intent_data[metadata][source]", "pennyai")
	back := ""
	if dealID > 0 {
		form.Set("payment_intent_data[metadata][deal_id]", strconv.Itoa(dealID))
		back = "&deal_id=" + strconv.Itoa(dealID) // Checkout returns to that deal's page
	}
	if attempt != "" {
		form.Set("payment_intent_data[metadata][deposit_key]", attempt)
		back += "&attempt=" + url.QueryEscape(attempt)
	}
	form.Set("success_url", baseURL+"?deposit=success"+back)
	form.Set("cancel_url", baseURL+"?deposit=cancel"+back)
	return form
}

// creditBrandDeposit records one Stripe deposit exactly once.
//
// The ledger INSERT is the FIRST mutation and carries ON CONFLICT DO NOTHING
// against the partial unique index on brand_transactions(stripe_id), so the
// storage layer decides the winner. A duplicate delivery affects zero rows and
// returns nil without touching the balance — Stripe gets its 200 and stops
// retrying. The balance UPDATE runs in the same transaction as the ledger
// INSERT, per the Revenue Rule that wallet balances never move outside the
// transaction holding the ledger row.
//
// A nil return means "settled" (credited now, or already credited earlier).
// A non-nil return means nothing was committed and the caller should let
// Stripe retry.
func (s *Server) creditBrandDeposit(brandUserID, stripeID string, amountCents, dealID int) error {
	if stripeID == "" {
		return fmt.Errorf("refusing to credit a deposit with an empty stripe id")
	}
	if amountCents <= 0 {
		return fmt.Errorf("refusing to credit a non-positive amount (%d cents)", amountCents)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback()

	if id, err := strconv.Atoi(brandUserID); err == nil {
		if err := lockBrandLedger(tx, id); err != nil {
			return err
		}
	}

	// Claim the payment_intent. Losers of the race affect zero rows.
	res, err := tx.Exec(`INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description, stripe_id, deal_id)
		VALUES (?, 'deposit', ?, 'Stripe deposit', ?, NULLIF(?, 0)) ON CONFLICT DO NOTHING`,
		brandUserID, amountCents, stripeID, dealID)
	if err != nil {
		return fmt.Errorf("recording ledger row: %w", err)
	}
	claimed, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("reading ledger insert result: %w", err)
	}
	if claimed != 1 {
		log.Printf("[stripe] duplicate payment_intent %s, already credited — skipping", stripeID)
		return nil
	}

	// Credit the balance in the same transaction. Upsert, so a brand with no
	// balance row yet never has its deposit silently swallowed.
	res, err = tx.Exec(`INSERT INTO brand_balance (brand_user_id, balance_cents, last_deposit_at)
		VALUES (?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT (brand_user_id) DO UPDATE SET
			balance_cents = brand_balance.balance_cents + ?,
			last_deposit_at = CURRENT_TIMESTAMP`,
		brandUserID, amountCents, amountCents)
	if err != nil {
		return fmt.Errorf("crediting balance: %w", err)
	}
	credited, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("reading balance update result: %w", err)
	}
	if credited != 1 {
		return fmt.Errorf("balance credit affected %d rows, want 1", credited)
	}
	// Owed fees first, then owed rebates: anything this deposit now covers
	// becomes payable to its shopper.
	if id, err := strconv.Atoi(brandUserID); err == nil {
		if err := markFundedRebates(tx, id); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing deposit: %w", err)
	}

	log.Printf("[stripe] credited %d cents to brand user %s (pi: %s)", amountCents, brandUserID, stripeID)
	return nil
}

// reverseBrandDeposit takes a card refund or a dispute of the Stripe deposit
// pi (owner decision 2026-12-14) back out of its brand's funds, once, as one
// deposit_reversed row, and pauses the brand's active deals, all in one
// transaction. kind is "refund", with cents the charge's total refunded so far
// as Stripe sends it (so it takes what earlier refunds did not), or "dispute",
// with ref the dispute id and cents the disputed amount. All of a deposit's
// reversals together never exceed it. A payment that is not a Groflo deposit,
// a replay and a late copy of an older refund change nothing. The balance may
// go negative (owed), never silently: the part it could not cover is recorded
// on the row (shortfall_cents) and logged. Card deposits still count as
// funding the moment they arrive.
func (s *Server) reverseBrandDeposit(pi, kind, ref string, cents int) error {
	if pi == "" || cents <= 0 {
		return nil
	}
	var brandID, deposited int
	err := s.db.QueryRow("SELECT brand_user_id, amount_cents FROM brand_transactions WHERE stripe_id = ? AND type = 'deposit'", pi).
		Scan(&brandID, &deposited)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // not a deposit Groflo credited
	}
	if err != nil {
		return fmt.Errorf("find deposit: %w", err)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback()

	// Lock order as at accept: the brand's deal rows (in id order), then its
	// ledger lock, then its balance.
	if _, err := tx.Exec("SELECT id FROM brand_deals WHERE brand_user_id = ? AND status = 'active' ORDER BY id FOR UPDATE", brandID); err != nil {
		return fmt.Errorf("lock deals: %w", err)
	}
	if err := lockBrandLedger(tx, brandID); err != nil {
		return err
	}
	// What this deposit's reversals took already: in all, and by refunds.
	var reversed, refunded int
	if err := tx.QueryRow(`SELECT COALESCE(SUM(amount_cents), 0),
			COALESCE(SUM(CASE WHEN starts_with(stripe_id, ?) THEN amount_cents END), 0)
		FROM brand_transactions WHERE brand_user_id = ? AND type = 'deposit_reversed' AND starts_with(stripe_id, ?)`,
		pi+":refund:", brandID, pi+":").Scan(&reversed, &refunded); err != nil {
		return fmt.Errorf("read reversals: %w", err)
	}
	amount, description := cents, "Card dispute"
	if kind == "refund" {
		amount, description, ref = cents-refunded, "Card refund", strconv.Itoa(cents)
	}
	if amount = min(amount, deposited-reversed); amount <= 0 {
		return nil // nothing left to take back
	}
	var rowID int
	err = tx.QueryRow(`INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description, stripe_id)
		VALUES (?, 'deposit_reversed', ?, ?, ?) ON CONFLICT DO NOTHING RETURNING id`,
		brandID, amount, description, pi+":"+kind+":"+ref).Scan(&rowID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // this event was recorded already
	}
	if err != nil {
		return fmt.Errorf("record reversal: %w", err)
	}
	if _, err := ledgerDebit(tx, brandID, amount, false); err != nil {
		return fmt.Errorf("debit balance: %w", err)
	}
	var balance int
	if err := tx.QueryRow("SELECT balance_cents FROM brand_balance WHERE brand_user_id = ?", brandID).Scan(&balance); err != nil {
		return fmt.Errorf("read balance: %w", err)
	}
	shortfall := min(amount, max(0, -balance))
	if shortfall > 0 {
		if _, err := tx.Exec("UPDATE brand_transactions SET shortfall_cents = ? WHERE id = ?", shortfall, rowID); err != nil {
			return fmt.Errorf("record shortfall: %w", err)
		}
	}
	res, err := tx.Exec("UPDATE brand_deals SET status = 'paused' WHERE brand_user_id = ? AND status = 'active'", brandID)
	if err != nil {
		return fmt.Errorf("pause deals: %w", err)
	}
	paused, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing reversal: %w", err)
	}

	log.Printf("[stripe] %s of payment_intent %s took %d cents back from brand %d; paused %d deals", kind, pi, amount, brandID, paused)
	if shortfall > 0 {
		log.Printf("[ledger] SHORTFALL brand %d: %d cents of the %s of payment_intent %s not covered; balance %d", brandID, shortfall, kind, pi, balance)
	}
	return nil
}

// verifyStripeSignature verifies a Stripe webhook signature (v1 scheme).
// Format: "t=timestamp,v1=signature[,v1=signature...]"
func verifyStripeSignature(payload []byte, sigHeader, secret string) bool {
	if sigHeader == "" {
		return false
	}

	var timestamp string
	var signatures []string
	for _, part := range strings.Split(sigHeader, ",") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "t":
			timestamp = kv[1]
		case "v1":
			signatures = append(signatures, kv[1])
		}
	}

	if timestamp == "" || len(signatures) == 0 {
		return false
	}

	// Replay protection: reject if timestamp is older than 5 minutes
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	if math.Abs(float64(time.Now().Unix()-ts)) > 300 {
		return false
	}

	// Compute expected signature
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(payload)
	expected := hex.EncodeToString(mac.Sum(nil))

	for _, sig := range signatures {
		if hmac.Equal([]byte(sig), []byte(expected)) {
			return true
		}
	}
	return false
}

// brandOwnsDeal reports whether dealID belongs to brandUserID.
func (s *Server) brandOwnsDeal(brandUserID string, dealID int) bool {
	var one int
	return s.db.QueryRow("SELECT 1 FROM brand_deals WHERE id = ? AND brand_user_id = ?", dealID, brandUserID).Scan(&one) == nil
}
