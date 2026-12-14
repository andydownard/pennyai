package main

import (
	"encoding/json"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"
)


// checkDealsForItems finds the first active, un-suppressed, in-budget deal that matches
// any of the added items. Nothing is offered unless the shopper turned on
// "Show sponsored deals" and the deal passes swapEligible, the rule restore
// and accept share.
//
//	slider 0-33 (convenience) = show only deals worth more than $1, 34-100 (savings) = show all
//	autotune ("Learn from my choices") ON: Penny decides based on accept/shown ratio (< 5% = stop showing)
func (s *Server) checkDealsForItems(userID string, addedItems []ListItem) *PendingSwap {
	if len(addedItems) == 0 {
		return nil
	}

	viewer := loadSwapViewer(s.db, userID)
	if !viewer.ok || !viewer.optedIn {
		return nil
	}

	// Load user slider and autotune settings
	var slider, autotune, acceptCount, shownCount int
	err := s.db.QueryRow(
		"SELECT penny_slider, penny_autotune, deal_accept_count, deal_shown_count FROM users WHERE id = ?",
		userID,
	).Scan(&slider, &autotune, &acceptCount, &shownCount)
	if err != nil {
		log.Printf("[swaps] failed to load user %s settings: %v", userID, err)
		return nil
	}

	// Autotune: stop showing if acceptance rate < 5% after 20+ offers
	if autotune == 1 && shownCount >= 20 {
		ratio := float64(acceptCount) / float64(shownCount)
		if ratio < 0.05 {
			return nil
		}
	}

	// Session-level frequency cap: max 3 pending (offered but not acted on) swaps at a time.
	// This prevents overwhelming users with too many swap suggestions during a single list-building session.
	// Only offers the shopper would still see count (livePendingSwaps, the
	// restore rule), so stale, edited or withheld offers never block new ones.
	const maxPendingSwaps = 3
	pending, err := s.livePendingSwaps(userID, viewer)
	if err != nil || len(pending) >= maxPendingSwaps {
		return nil
	}

	// Offer only a deal with budget room for one full accept and, with
	// BRAND_FUNDS_REQUIRED, brand funds for it.
	fundedFilter := "AND " + s.dealOfferableSQL("brand_deals")

	// Load active deals with price comparison & why data
	rows, err := s.db.Query(`
		SELECT id, competitor_product, offer_brand, offer_product, discount_cents,
		       total_budget_cents, budget_spent_cents, budget_reserved_cents,
		       offer_price_cents, competitor_price_cents,
		       offer_size, competitor_size,
		       offer_unit_price, competitor_unit_price,
		       why_bullets, allergen_notes,
		       deal_type, quantity_offered, trial_product_name, trial_size, campaign_tag,
		       COALESCE(ends_at,''),
		       COALESCE(category_id, 0),
		       COALESCE(product_description, ''),
		       COALESCE(key_benefits, '[]'),
		       COALESCE(brand_story, ''),
		       max_rebate_cents, platform_fee_cents, require_verified_identity,
		       receipt_grace_days, upc, COALESCE(brand_user_id, 0)
		FROM brand_deals
		WHERE status = 'active'
		  AND (starts_at <= datetime('now') OR starts_at IS NULL)
		  AND (ends_at IS NULL OR ends_at >= datetime('now'))
		  ` + fundedFilter + `
	`)
	if err != nil {
		log.Printf("[swaps] failed to load deals: %v", err)
		return nil
	}
	defer rows.Close()

	type activeDeal struct {
		ID                      int
		CompetitorProduct       string
		OfferBrand              string
		OfferProduct            string
		DiscountCents           int
		BudgetRemaining         int
		OfferPriceCents         int
		CompetitorPriceCents    int
		OfferSize               string
		CompetitorSize          string
		OfferUnitPrice          string
		CompetitorUnitPrice     string
		WhyBulletsJSON          string
		AllergenNotes           string
		DealType                string
		QuantityOffered         int
		TrialProductName        string
		TrialSize               string
		CampaignTag             string
		EndsAt                  string
		CategoryID              int
		ProductDescription      string
		KeyBenefitsJSON         string
		BrandStory              string
		MaxRebateCents          int
		PlatformFeeCents        int
		RequireVerifiedIdentity int
		ReceiptGraceDays        int
		UPC                     string
		BrandUserID             int
	}
	var deals []activeDeal
	for rows.Next() {
		var d activeDeal
		var budgetTotal, budgetSpent, budgetReserved int
		if err := rows.Scan(&d.ID, &d.CompetitorProduct, &d.OfferBrand, &d.OfferProduct,
			&d.DiscountCents, &budgetTotal, &budgetSpent, &budgetReserved,
			&d.OfferPriceCents, &d.CompetitorPriceCents,
			&d.OfferSize, &d.CompetitorSize,
			&d.OfferUnitPrice, &d.CompetitorUnitPrice,
			&d.WhyBulletsJSON, &d.AllergenNotes,
			&d.DealType, &d.QuantityOffered, &d.TrialProductName, &d.TrialSize, &d.CampaignTag,
			&d.EndsAt, &d.CategoryID,
			&d.ProductDescription, &d.KeyBenefitsJSON, &d.BrandStory,
			&d.MaxRebateCents, &d.PlatformFeeCents, &d.RequireVerifiedIdentity,
			&d.ReceiptGraceDays, &d.UPC, &d.BrandUserID); err != nil {
			continue
		}
		// Reserved money (fully_free accepts awaiting a receipt, REB-10) is not
		// available. A fully_free offer needs room for one more reservation, or
		// the shopper's tap would only meet "Deal budget exhausted".
		d.BudgetRemaining = budgetTotal - budgetSpent - budgetReserved
		need := 1
		if d.DealType == "fully_free" {
			need = d.MaxRebateCents + swapAcceptFeeCents
		}
		if need < 1 {
			need = 1
		}
		if d.BudgetRemaining >= need || budgetTotal == 0 { // 0 budget = unlimited
			deals = append(deals, d)
		}
	}

	for _, item := range addedItems {

		// Dynamic auction: collect all eligible deals for this item, then pick the best
		type auctionCandidate struct {
			deal     activeDeal
			bidScore float64 // effective bid = discount_cents × predicted_acceptance
		}
		var candidates []auctionCandidate

		for _, deal := range deals {
			// Case-insensitive fuzzy match: check if competitor product appears in item
			if !dealMatchesItem(deal.CompetitorProduct, item.Brand, item.Name) {
				continue
			}

			// SAFETY: the one eligibility rule (allergens, fully_free gates).
			if !swapEligible(s.db, userID, viewer, swapDealGate{
				id: deal.ID, brandUserID: deal.BrandUserID, dealType: deal.DealType, allergenNotes: deal.AllergenNotes,
				offerProduct: deal.OfferProduct, offerBrand: deal.OfferBrand, trialProductName: deal.TrialProductName,
				requireVerifiedIdentity: deal.RequireVerifiedIdentity,
			}) {
				continue
			}

			// Manual slider at the convenience end (0-33): only deals worth more than $1
			if autotune == 0 && sliderPrefersConvenience(slider) && deal.DiscountCents <= 100 && deal.DealType != "fully_free" {
				continue
			}

			// Check suppression (3+ declines = permanent suppress)
			var declineCount int
			s.db.QueryRow("SELECT decline_count FROM swap_suppressions WHERE user_id = ? AND deal_id = ?",
				userID, deal.ID).Scan(&declineCount)
			if declineCount >= 3 {
				continue
			}

			// 1-swap-per-user-per-campaign: don't re-offer a deal already accepted
			var priorAccepts int
			s.db.QueryRow("SELECT COUNT(*) FROM swap_events WHERE user_id = ? AND deal_id = ? AND action = 'accepted'",
				userID, deal.ID).Scan(&priorAccepts)
			if priorAccepts > 0 {
				continue
			}

			// Prediction filter: suppress deals where confidence is high and acceptance rate is very low
			predRate := 0.5 // neutral default
			if autotune == 1 {
				pRate, predConf := s.getUserSwapPrediction(userID, deal.CategoryID, deal.OfferBrand)
				predRate = pRate
				if predConf >= 0.5 && predRate < 0.10 {
					log.Printf("[swaps] prediction filter: skipping deal %d for user %s (predicted acceptance %.1f%%, confidence %.2f)",
						deal.ID, userID, predRate*100, predConf)
					continue
				}
			}

			// Compute auction bid score: discount × predicted acceptance rate
			bidScore := float64(deal.DiscountCents) * predRate
			candidates = append(candidates, auctionCandidate{deal: deal, bidScore: bidScore})
		}

		if len(candidates) == 0 {
			continue
		}

		// Sort by bid score descending — highest effective bid wins
		sort.Slice(candidates, func(i, j int) bool {
			return candidates[i].bidScore > candidates[j].bidScore
		})

		// Winner is the first candidate
		winner := candidates[0]
		deal := winner.deal

		// Log auction results: winner gets 'offered', losers get 'outbid'
		if len(candidates) > 1 {
			log.Printf("[auction] %d candidates for item %q — winner: deal %d (bid %.1f), %d outbid",
				len(candidates), item.Name, deal.ID, winner.bidScore, len(candidates)-1)
			for _, loser := range candidates[1:] {
				s.db.Exec("INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, ?, 'outbid')",
					userID, loser.deal.ID, item.ID)
			}
		}

		{
			// Found a match via auction! Log the offer and return it
			// The offer is bound to the item as stored now (offerItemKey).
			var curName, curBrand string
			if err := s.db.QueryRow("SELECT name, COALESCE(brand, '') FROM list_items WHERE id = ?", item.ID).Scan(&curName, &curBrand); err != nil {
				log.Printf("[swaps] item %d vanished before the offer: %v", item.ID, err)
				return nil
			}
			s.db.Exec("INSERT INTO swap_events (user_id, deal_id, item_id, action, item_key) VALUES (?, ?, ?, 'offered', ?)",
				userID, deal.ID, item.ID, offerItemKey(curName, curBrand))
			s.db.Exec("UPDATE users SET deal_shown_count = deal_shown_count + 1 WHERE id = ?", userID)

			// Parse why_bullets JSON array
			var whyBullets []string
			if deal.WhyBulletsJSON != "" && deal.WhyBulletsJSON != "[]" {
				if err := json.Unmarshal([]byte(deal.WhyBulletsJSON), &whyBullets); err != nil {
					log.Printf("[swaps] failed to parse why_bullets for deal %d: %v", deal.ID, err)
				}
			}

			// Enrich with real BlueCart/Walmart pricing if available
			offerPriceCents := deal.OfferPriceCents
			competitorPriceCents := deal.CompetitorPriceCents
			offerSize := deal.OfferSize
			competitorSize := deal.CompetitorSize
			offerUnitPrice := deal.OfferUnitPrice
			competitorUnitPrice := deal.CompetitorUnitPrice

			if s.config.BlueCartAPIKey != "" {
				zip := s.getUserZip(userID)
				if zip != "" {
					category := item.Department
					if offerPrice, err := s.fetchBrandPrice(s.config.BlueCartAPIKey, deal.OfferBrand, category, zip); err == nil {
						offerPriceCents = offerPrice.PriceCents
						if offerPrice.UnitPrice != "" {
							offerUnitPrice = offerPrice.UnitPrice
						}
						if offerPrice.Size != "" {
							offerSize = offerPrice.Size
						}
					}
					if compPrice, err := s.fetchBrandPrice(s.config.BlueCartAPIKey, deal.CompetitorProduct, category, zip); err == nil {
						competitorPriceCents = compPrice.PriceCents
						if compPrice.UnitPrice != "" {
							competitorUnitPrice = compPrice.UnitPrice
						}
						if compPrice.Size != "" {
							competitorSize = compPrice.Size
						}
					}
				}
			}

			// Store-aware pricing: override with actual store prices if available
			storeName := ""
			storePriced := false // a store price replaced a shelf price: unit-price strings are stale
			userStoreID := s.getUserActiveStoreID(userID)
			if userStoreID > 0 {
				if storePrice, found := s.getStorePrice(userStoreID, deal.OfferProduct, deal.OfferBrand); found {
					offerPriceCents = storePrice
					storePriced = true
				}
				if storePrice, found := s.getStorePrice(userStoreID, deal.CompetitorProduct, ""); found {
					competitorPriceCents = storePrice
					storePriced = true
				}
				// Get store name for display
				s.db.QueryRow("SELECT name FROM stores WHERE id = ?", userStoreID).Scan(&storeName)
			}

			// A saving only when the unit price is lower (FIX_LIST 47).
			savingsPercent := unitSavingsPercent(offerPriceCents, competitorPriceCents, offerSize, competitorSize, offerUnitPrice, competitorUnitPrice, storePriced)

			return &PendingSwap{
				DealID:            deal.ID,
				ItemID:            item.ID,
				OfferBrand:        deal.OfferBrand,
				OfferProduct:      deal.OfferProduct,
				CompetitorProduct: deal.CompetitorProduct,
				DiscountCents:     deal.DiscountCents,
				OfferPriceCents:    offerPriceCents,
				OriginalPriceCents: competitorPriceCents,
				OfferSize:          offerSize,
				OriginalSize:       competitorSize,
				OfferUnitPrice:     offerUnitPrice,
				OriginalUnitPrice:  competitorUnitPrice,
				SavingsPercent:     savingsPercent,
				ReceiptBy:          swapReceiptBy(time.Now().UTC(), deal.DealType, deal.ReceiptGraceDays, deal.EndsAt).Format(time.RFC3339),
				WhyBullets:         whyBullets,
				AllergenWarning:    deal.AllergenNotes,
				DealType:           deal.DealType,
				QuantityOffered:    deal.QuantityOffered,
				TrialProductName:   deal.TrialProductName,
				TrialSize:          deal.TrialSize,
				CampaignTag:        deal.CampaignTag,
				EndsAt:             deal.EndsAt,
				StoreName:          storeName,
				ProductDescription: deal.ProductDescription,
				BrandStory:         deal.BrandStory,
				KeyBenefits:        parseKeyBenefits(deal.KeyBenefitsJSON),
				MaxRebateCents:     deal.MaxRebateCents,
				UPC:                deal.UPC,
			}
		}
	}

	return nil
}

// unitSavingsPercent is how much less the offer costs per unit, in whole
// percent, or 0 when it costs the same or more, or when the units are unknown
// or not comparable (FIX_LIST 47). Prices over sizes decide first (they follow
// store prices); unit-price strings are used only when the sizes cannot be
// read and no store price replaced a shelf price (storePriced).
func unitSavingsPercent(offerCents, compCents int, offerSize, compSize, offerUnit, compUnit string, storePriced bool) int {
	var o, c float64
	oq, odim := parseQuantity(offerSize)
	cq, cdim := parseQuantity(compSize)
	switch {
	case offerCents > 0 && compCents > 0 && odim != "" && odim == cdim:
		o, c = float64(offerCents)/oq, float64(compCents)/cq
	case !storePriced:
		ou, oudim := parseUnitPrice(offerUnit)
		cu, cudim := parseUnitPrice(compUnit)
		if oudim == "" || oudim != cudim {
			return 0
		}
		o, c = ou, cu
	default:
		return 0
	}
	if o <= 0 || c <= 0 || o >= c {
		return 0
	}
	return int((c-o)/c*100 + 1e-9)
}

// unitFactors maps a unit to its dimension and its size in the dimension's
// base unit: ounces of weight, millilitres of volume, or a count.
var unitFactors = map[string]struct {
	dim    string
	factor float64
}{
	"oz": {"weight", 1}, "ounce": {"weight", 1}, "ounces": {"weight", 1},
	"lb": {"weight", 16}, "lbs": {"weight", 16}, "pound": {"weight", 16}, "pounds": {"weight", 16},
	"g": {"weight", 0.0352739619}, "gram": {"weight", 0.0352739619}, "grams": {"weight", 0.0352739619},
	"kg": {"weight", 35.2739619},
	"fl oz": {"volume", 29.5735296}, "floz": {"volume", 29.5735296},
	"ml": {"volume", 1}, "l": {"volume", 1000}, "liter": {"volume", 1000}, "litre": {"volume", 1000},
	"ct": {"count", 1}, "count": {"count", 1}, "ea": {"count", 1}, "each": {"count", 1},
}

func lookupUnit(u string) (string, float64) {
	u = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u)), ".")
	u = strings.Join(strings.Fields(u), " ")
	if f, ok := unitFactors[u]; ok {
		return f.dim, f.factor
	}
	return "", 0
}

// parseQuantity reads a size like "16 oz", "1 lb", "500g" or "32 fl oz" into
// an amount of the dimension's base unit. An unknown unit gives dim "".
func parseQuantity(size string) (float64, string) {
	s := strings.TrimSpace(size)
	i := 0
	for i < len(s) && (s[i] == '.' || (s[i] >= '0' && s[i] <= '9')) {
		i++
	}
	n, err := strconv.ParseFloat(s[:i], 64)
	if err != nil || n <= 0 {
		return 0, ""
	}
	dim, factor := lookupUnit(s[i:])
	if dim == "" {
		return 0, ""
	}
	return n * factor, dim
}

// parseUnitPrice reads "$0.28/oz" into cents per base unit and its dimension.
func parseUnitPrice(s string) (float64, string) {
	idx := strings.Index(s, "/")
	if idx <= 0 {
		return 0, ""
	}
	f, err := strconv.ParseFloat(strings.TrimPrefix(strings.TrimSpace(s[:idx]), "$"), 64)
	dim, factor := lookupUnit(s[idx+1:])
	if dim == "" || err != nil || f <= 0 {
		return 0, ""
	}
	return f * 100 / factor, dim
}

// swapReceiptWindow is how long a shopper has to add the receipt after an
// accept: the fully_free reservation window, else the deal's receipt grace
// days (7 when unset). The brand-funds hold (ledgerHoldAtAccept) and the
// deadline Penny shows both use it, so they never disagree.
func swapReceiptWindow(dealType string, graceDays int) time.Duration {
	if dealType == "fully_free" {
		return fullyFreeReservationTTL
	}
	if graceDays <= 0 {
		graceDays = 7
	}
	return time.Duration(graceDays) * 24 * time.Hour
}

// swapReceiptBy is the deadline shown for adding the receipt: now plus
// swapReceiptWindow, and never after the deal ends.
func swapReceiptBy(now time.Time, dealType string, graceDays int, endsAt string) time.Time {
	by := now.Add(swapReceiptWindow(dealType, graceDays))
	if endsAt != "" {
		if end, err := parseDBTime(endsAt); err == nil && end.Before(by) {
			by = end
		}
	}
	return by
}

// allergenSynonyms maps a declared allergen (singular, lowercase) to the words
// that reveal it in a deal's text. Deliberately broad: a false match only
// withholds a swap, a miss can hurt someone (REB-11).
var allergenSynonyms = map[string][]string{
	"dairy":     {"milk", "dairy", "butter", "cheese", "cream", "whey", "casein", "lactose", "yogurt"},
	"milk":      {"milk", "dairy", "butter", "cheese", "cream", "whey", "casein", "lactose", "yogurt"},
	"peanut":    {"peanut", "groundnut"},
	"tree nut":  {"almond", "walnut", "cashew", "pecan", "pistachio", "hazelnut", "macadamia", "nut"},
	"nut":       {"almond", "walnut", "cashew", "pecan", "pistachio", "hazelnut", "macadamia", "nut"},
	"gluten":    {"wheat", "gluten", "barley", "rye", "malt"},
	"wheat":     {"wheat", "gluten", "barley", "rye", "malt"},
	"egg":       {"egg", "albumin"},
	"soy":       {"soy", "soya", "edamame", "tofu"},
	"shellfish": {"shrimp", "crab", "lobster", "prawn", "shellfish"},
	"fish":      {"fish", "salmon", "tuna", "cod", "anchov"},
	"sesame":    {"sesame", "tahini"},
}

// allergenTerms returns the words that match one declared allergen: the
// allergen itself, its singular forms, and their synonyms.
func allergenTerms(allergen string) []string {
	forms := []string{allergen}
	if len(allergen) > 3 {
		if strings.HasSuffix(allergen, "es") {
			forms = append(forms, strings.TrimSuffix(allergen, "es"))
		}
		if strings.HasSuffix(allergen, "s") {
			forms = append(forms, strings.TrimSuffix(allergen, "s"))
		}
	}
	terms := append([]string{}, forms...)
	for _, f := range forms {
		terms = append(terms, allergenSynonyms[f]...)
	}
	return terms
}

// dealBlockedByAllergens is the allergen hard filter: true when the deal must
// not be offered or accepted to a household with these allergens. Both the
// offer path (checkDealsForItems) and the accept path call it. Blank
// allergens are ignored; with any real allergen declared, a deal whose
// allergen notes are blank is blocked (fail closed), and otherwise a deal is
// blocked when its notes, product or brand contain any allergen term.
func dealBlockedByAllergens(allergens []string, allergenNotes, offerProduct, offerBrand string) bool {
	var declared []string
	for _, a := range allergens {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" {
			declared = append(declared, a)
		}
	}
	if len(declared) == 0 {
		return false
	}
	if strings.TrimSpace(allergenNotes) == "" {
		return true
	}
	dealText := strings.ToLower(allergenNotes + " " + offerProduct + " " + offerBrand)
	for _, allergen := range declared {
		for _, term := range allergenTerms(allergen) {
			if term != "" && strings.Contains(dealText, term) {
				return true
			}
		}
	}
	return false
}

// fullyFreeMinAccountAge is the fully_free cooling period: a younger account
// cannot accept a fully_free deal.
const fullyFreeMinAccountAge = 72 * time.Hour

// fullyFreeBlocked applies the fully_free fraud gates: the account age
// (fullyFreeMinAccountAge), a verified (Clerk) identity when the deal requires
// one, and one accepted redemption per deal per household. It fails closed:
// any read error, including a missing user or no created_at, blocks.
// At accept time q is the transaction, after the household advisory lock.
func fullyFreeBlocked(q dbExecer, userID string, dealID, requireVerifiedIdentity int) bool {
	var young bool
	var clerkID string
	var hhID int64
	if err := q.QueryRow(
		"SELECT "+accountYoungerSQL+", COALESCE(u.clerk_user_id,''), COALESCE(u.household_id, 0) FROM users u WHERE u.id = ?",
		fullyFreeMinAccountAge.Seconds(), userID,
	).Scan(&young, &clerkID, &hhID); err != nil || young {
		return true
	}
	// A verified identity is a Rally (Clerk) sign-in.
	if requireVerifiedIdentity == 1 && clerkID == "" {
		return true
	}
	// Household-level dedup: max 1 fully_free redemption per deal per household.
	if hhID > 0 {
		var hhAccepts int
		if err := q.QueryRow(`SELECT COUNT(*) FROM swap_events se
			JOIN users u ON u.id = se.user_id
			WHERE se.deal_id = ? AND se.action = 'accepted' AND u.household_id = ?`,
			dealID, hhID).Scan(&hhAccepts); err != nil || hhAccepts > 0 {
			return true
		}
	}
	return false
}


// parseKeyBenefits parses a JSON array of strings, returning nil on empty/invalid.
func parseKeyBenefits(jsonStr string) []string {
	if jsonStr == "" || jsonStr == "[]" {
		return nil
	}
	var benefits []string
	if err := json.Unmarshal([]byte(jsonStr), &benefits); err != nil {
		return nil
	}
	if len(benefits) == 0 {
		return nil
	}
	return benefits
}

