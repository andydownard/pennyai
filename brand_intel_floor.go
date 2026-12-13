package main

// =============================================================================
// Category intel privacy floor (FIX_LIST row 15)
//
// A brand sees other brands' swap numbers only as totals over their live
// deals: never its own deals mixed in (so it cannot subtract itself out),
// never a paused, pending or rejected deal, and only when enough brands and
// shoppers stand behind each number: at least minIntelBrands other brand
// accounts and minAggregateShoppers shoppers (handlers_brand_payments.go).
// A number that fails is hidden: 0, with its *_hidden flag set. Category
// intel, the deal optimizer's benchmark, competitive intel and the category
// report all use this one rule.
// =============================================================================

// rivalLiveDeal selects other brands' live deals. bd is brand_deals; its one
// argument is the caller's brand_user_id. A deal with no brand account (a
// house deal) is not a brand.
const rivalLiveDeal = "bd.status = 'active' AND bd.brand_user_id IS NOT NULL AND bd.brand_user_id <> ?"

// Scopes: which part of the market a total covers, as a condition on bd and
// its arguments. They are fixed strings in code; only their arguments vary.
const (
	scopeCompetitorLike = `bd.competitor_product ILIKE ? ESCAPE '\'` // category intel's search term
	scopeSameCompetitor = "LOWER(bd.competitor_product) = LOWER(?)"  // the optimizer's benchmark
	scopeCategory       = "bd.category_id = ?"
	scopeParentCategory = "bd.category_id IN (SELECT id FROM categories WHERE parent_category = ?)"
	scopeSubcategory    = "bd.category_id IN (SELECT id FROM categories WHERE parent_category = ? AND name = ?)"
)

// passesIntelFloor reports whether a number with this many other brands and
// shoppers behind it may be shown.
func passesIntelFloor(brands, shoppers int) bool {
	return brands >= minIntelBrands && shoppers >= minAggregateShoppers
}

// rivalTotals is what other brands' live deals in one scope add up to. A count
// whose floor fails is 0 and its flag false; accepts show only when offers do.
type rivalTotals struct {
	Deals        int // live deals that were offered to shoppers
	Offered      int
	Accepted     int
	OffersShown  bool
	AcceptsShown bool
}

// Rate is accepts over offers, and whether it may be shown.
func (t rivalTotals) Rate() (float64, bool) {
	if !t.AcceptsShown || t.Offered == 0 {
		return 0, false
	}
	return float64(t.Accepted) / float64(t.Offered), true
}

// rivalCategoryTotals counts offers and accepts on other brands' live deals in
// scope (one of the scope constants, with its arguments), behind the floor.
func rivalCategoryTotals(db dbExecer, callerBrandID string, scope string, args ...interface{}) (rivalTotals, error) {
	var t rivalTotals
	var offerShoppers, acceptShoppers, offerBrands, acceptBrands int
	err := db.QueryRow(`
		SELECT COUNT(DISTINCT CASE WHEN se.action = 'offered' THEN bd.id END),
			   COUNT(CASE WHEN se.action = 'offered' THEN 1 END),
			   COUNT(CASE WHEN se.action = 'accepted' THEN 1 END),
			   COUNT(DISTINCT CASE WHEN se.action = 'offered' THEN se.user_id END),
			   COUNT(DISTINCT CASE WHEN se.action = 'accepted' THEN se.user_id END),
			   COUNT(DISTINCT CASE WHEN se.action = 'offered' THEN bd.brand_user_id END),
			   COUNT(DISTINCT CASE WHEN se.action = 'accepted' THEN bd.brand_user_id END)
		FROM brand_deals bd
		JOIN swap_events se ON se.deal_id = bd.id AND se.action IN ('offered', 'accepted')
		WHERE `+rivalLiveDeal+` AND (`+scope+`)`,
		append([]interface{}{callerBrandID}, args...)...,
	).Scan(&t.Deals, &t.Offered, &t.Accepted, &offerShoppers, &acceptShoppers, &offerBrands, &acceptBrands)
	if err != nil {
		return rivalTotals{}, err
	}
	t.OffersShown = passesIntelFloor(offerBrands, offerShoppers)
	t.AcceptsShown = t.OffersShown && passesIntelFloor(acceptBrands, acceptShoppers)
	if !t.OffersShown {
		t.Deals, t.Offered = 0, 0
	}
	if !t.AcceptsShown {
		t.Accepted = 0
	}
	return t, nil
}

// rivalDealRates is the acceptance rate of each of other brands' live deals in
// one category, to rank the caller's deals against. Only a rank leaves the
// server, never a rate.
func rivalDealRates(db dbExecer, callerBrandID string, categoryID int) ([]float64, error) {
	rows, err := db.Query(`
		SELECT COUNT(CASE WHEN se.action = 'offered' THEN 1 END),
			   COUNT(CASE WHEN se.action = 'accepted' THEN 1 END)
		FROM brand_deals bd
		LEFT JOIN swap_events se ON se.deal_id = bd.id
		WHERE `+rivalLiveDeal+` AND `+scopeCategory+`
		GROUP BY bd.id`, callerBrandID, categoryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rates []float64
	for rows.Next() {
		var offered, accepted int
		if err := rows.Scan(&offered, &accepted); err != nil {
			return nil, err
		}
		rate := 0.0
		if offered > 0 {
			rate = float64(accepted) / float64(offered)
		}
		rates = append(rates, rate)
	}
	return rates, rows.Err()
}

// rankBand is a deal's rank among other brands' live deals, as a band too wide
// for two or three deals to tell each other apart. Below the floor only the
// band is shown.
func rankBand(rank int) string {
	switch {
	case rank <= 0:
		return ""
	case rank <= 3:
		return "top 3"
	case rank <= 10:
		return "4 to 10"
	default:
		return "below 10"
	}
}
