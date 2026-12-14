package main

// Security review 2026-12-14, item 5. /brand/competitive-intel gives the
// caller's own offered and accepted counts and its rate through the
// five-shopper floor (shownCount, shownPercent), like every other brand count,
// and gives a rank and its band only when both the category average and the
// caller's own rate are shown.

import (
	"testing"
)

// The review's confirming test, inverted: one shopper offered and accepted.
func TestSec_CompetitiveIntel_OneShopperWithheld(t *testing.T) {
	server := newTestServer(t)
	brandCookie, brandID := mlFundedBrand(t, server, "intel@secrev.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	server.db.Exec("UPDATE brand_deals SET category_id = (SELECT MIN(id) FROM categories) WHERE id = ?", dealID)
	server.db.Exec("INSERT INTO users (id) VALUES ('secrev-lone-shopper') ON CONFLICT DO NOTHING")
	server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action) VALUES ('secrev-lone-shopper', ?, 'offered')", dealID)
	server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action) VALUES ('secrev-lone-shopper', ?, 'accepted')", dealID)

	deal := competitiveDeal(t, intelGet(t, server.handleCompetitiveIntel, brandCookie, "/brand/competitive-intel"), dealID)
	for _, k := range []string{"total_offered", "total_accepted", "your_acceptance_rate"} {
		if v, present := deal[k]; !present || v != nil {
			t.Errorf("%s = %v (present %v), want null", k, v, present)
		}
	}
	if deal["category_rank"].(float64) != 0 || deal["category_rank_band"] != "" {
		t.Errorf("rank %v band %q from one shopper, want neither", deal["category_rank"], deal["category_rank_band"])
	}
}

// Four accepting shoppers: the offers show, the accepts and the rate do not.
func TestSec_CompetitiveIntel_AcceptsUnderFloorHideTheRate(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := brandRegister(t, server, "sec-ci-four@brand.com", "password1234", "FourCo")
	dealID := intelDeal(t, server, cookie, "Milk", 10, 4)

	deal := competitiveDeal(t, intelGet(t, server.handleCompetitiveIntel, cookie, "/brand/competitive-intel"), dealID)
	if deal["total_offered"] != float64(10) {
		t.Errorf("total_offered %v, want 10", deal["total_offered"])
	}
	if deal["total_accepted"] != nil || deal["your_acceptance_rate"] != nil {
		t.Errorf("accepted %v rate %v from 4 shoppers, want both null", deal["total_accepted"], deal["your_acceptance_rate"])
	}
}

// Five accepting shoppers: everything of the caller's own shows.
func TestSec_CompetitiveIntel_FiveShoppersShown(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := brandRegister(t, server, "sec-ci-five@brand.com", "password1234", "FiveCo")
	dealID := intelDeal(t, server, cookie, "Milk", 10, 5)

	deal := competitiveDeal(t, intelGet(t, server.handleCompetitiveIntel, cookie, "/brand/competitive-intel"), dealID)
	if deal["total_offered"] != float64(10) || deal["total_accepted"] != float64(5) || !near(deal["your_acceptance_rate"], 0.5) {
		t.Errorf("own numbers %v / %v / %v, want 10 / 5 / 0.5", deal["total_offered"], deal["total_accepted"], deal["your_acceptance_rate"])
	}
}

// One rival brand keeps the category average hidden, so the rank band is not
// given either: with a handful of rival deals it would place the caller's rate.
func TestSec_CompetitiveIntel_NoRankBandWhenAverageHidden(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "sec-ci-band-a@brand.com", "password1234", "ACo")
	cookieB, _ := brandRegister(t, server, "sec-ci-band-b@brand.com", "password1234", "BCo")
	dealA := intelDeal(t, server, cookieA, "Milk", 10, 5)
	intelDeal(t, server, cookieB, "Milk", 8, 6)

	deal := competitiveDeal(t, intelGet(t, server.handleCompetitiveIntel, cookieA, "/brand/competitive-intel"), dealA)
	if deal["category_avg_hidden"] != true {
		t.Fatalf("one rival brand: want the average hidden, got %v", deal)
	}
	if deal["category_rank"].(float64) != 0 || deal["category_rank_band"] != "" {
		t.Errorf("average hidden: want no rank and no band, got %v (%q)", deal["category_rank"], deal["category_rank_band"])
	}
}
