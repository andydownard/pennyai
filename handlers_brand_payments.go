package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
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
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback()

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
	if _, err := tx.Exec(`INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description, stripe_id)
		VALUES (?, 'deposit', ?, 'Balance deposit (test)', '')`, brandUserID, amountCents); err != nil {
		return fmt.Errorf("recording ledger row: %w", err)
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
	if checkRateLimitBucket(&brandDepositLimiter, brandDepositKey{s, bs.BrandUserID}, brandDepositWindow, brandDepositMax) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many deposit attempts. Try again later."})
		return
	}

	var req struct {
		AmountCents int `json:"amount_cents"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	if req.AmountCents < 5000 { // $50 minimum
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Minimum deposit is $50.00"})
		return
	}

	// If Stripe is configured, create a Checkout Session (redirect flow).
	// Otherwise, fall back to direct credit (dev/test mode).
	if s.config.StripeSecretKey != "" {
		// Stripe must redirect back to the BRAND PORTAL.
		// Hardcode to the known working domain — Origin header is unreliable
		// (may be empty behind proxies, or may contain a non-resolving subdomain).
		baseURL := "https://brands.groflo.io"
		log.Printf("[stripe] deposit: using baseURL=%s (origin was %q)", baseURL, r.Header.Get("Origin"))

		form := buildDepositCheckoutForm(bs.BrandUserID, req.AmountCents, baseURL)

		httpReq, _ := http.NewRequest("POST", "https://api.stripe.com/v1/checkout/sessions", strings.NewReader(form.Encode()))
		httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		httpReq.SetBasicAuth(s.config.StripeSecretKey, "")

		resp, err := stripeHTTPClient.Do(httpReq)
		if err != nil {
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
			log.Printf("[stripe] failed to parse checkout session response (status %d): %v", resp.StatusCode, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Payment service error"})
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

	// Test-only fallback: credit directly, balance and ledger in one transaction.
	if err := s.creditTestDeposit(bs.BrandUserID, req.AmountCents); err != nil {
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

// =============================================================================
// STRIPE WEBHOOK (M5)
// =============================================================================

func (s *Server) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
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

		if err := s.creditBrandDeposit(brandUserID, pi.Object.ID, pi.Object.Amount); err != nil {
			// Tell Stripe to retry: nothing was committed.
			log.Printf("[stripe] crediting payment_intent %s failed: %v", pi.Object.ID, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not record deposit"})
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
func buildDepositCheckoutForm(brandUserID string, amountCents int, baseURL string) url.Values {
	form := url.Values{}
	form.Set("mode", "payment")
	form.Set("line_items[0][price_data][currency]", "usd")
	form.Set("line_items[0][price_data][product_data][name]", "Groflo Brand Account Deposit")
	form.Set("line_items[0][price_data][unit_amount]", strconv.Itoa(amountCents))
	form.Set("line_items[0][quantity]", "1")
	form.Set("payment_intent_data[metadata][brand_user_id]", brandUserID)
	form.Set("payment_intent_data[metadata][source]", "pennyai")
	form.Set("success_url", baseURL+"?deposit=success")
	form.Set("cancel_url", baseURL+"?deposit=cancel")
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
func (s *Server) creditBrandDeposit(brandUserID, stripeID string, amountCents int) error {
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

	// Claim the payment_intent. Losers of the race affect zero rows.
	res, err := tx.Exec(`INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description, stripe_id)
		VALUES (?, 'deposit', ?, 'Stripe deposit', ?) ON CONFLICT DO NOTHING`,
		brandUserID, amountCents, stripeID)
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

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing deposit: %w", err)
	}

	log.Printf("[stripe] credited %d cents to brand user %s (pi: %s)", amountCents, brandUserID, stripeID)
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
