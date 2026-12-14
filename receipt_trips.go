package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// =============================================================================
// Durable trips, receipt-line matching and the proven-line result
// (FIX_LIST rows 8 and 31, build requirement 5, release review items 1 and 6).
//
// A trip is a snapshot taken before a list is cleared: the store, the
// household, and for each accepted swap who gets the rebate, the product and
// pack size it covers, and the purchase deadline. A receipt scan names a trip,
// and only that trip's acceptances can be proven by it. A line proves an
// acceptance only when brand, product, pack size, store and purchase date all
// match; a line that is only probably right goes to the shopper's check-item
// review and is never verified on its own.
// =============================================================================

// One-time data migrations of the deploy (data_migrations names).
const (
	acceptanceHouseholdsMigration  = "pr160_acceptance_households"
	orphanAcceptanceTripsMigration = "pr160_orphan_acceptance_trips"
)

// initReceiptTripSchema adds the trip tables and columns. Additive only.
func initReceiptTripSchema(db *sql.DB) error {
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS trips (
			id           SERIAL PRIMARY KEY,
			user_id      TEXT NOT NULL REFERENCES users(id),
			household_id INTEGER,
			store_name   TEXT NOT NULL DEFAULT '',
			created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`); err != nil {
		return fmt.Errorf("creating trips table: %w", err)
	}
	// One row per acceptance, ever: swap_event_id is unique, so an acceptance
	// belongs to exactly one trip however many clears race.
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS trip_swaps (
			id             SERIAL PRIMARY KEY,
			trip_id        INTEGER NOT NULL REFERENCES trips(id),
			swap_event_id  INTEGER NOT NULL UNIQUE,
			deal_id        INTEGER NOT NULL,
			rebate_user_id TEXT NOT NULL REFERENCES users(id),
			offer_brand    TEXT NOT NULL DEFAULT '',
			offer_product  TEXT NOT NULL DEFAULT '',
			offer_size     TEXT NOT NULL DEFAULT '',
			accepted_at    TIMESTAMPTZ NOT NULL,
			deadline       TIMESTAMPTZ NOT NULL,
			created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`); err != nil {
		return fmt.Errorf("creating trip_swaps table: %w", err)
	}
	createIndexIfNotExists(db, "CREATE INDEX IF NOT EXISTS idx_trip_swaps_trip ON trip_swaps(trip_id)")
	createIndexIfNotExists(db, "CREATE INDEX IF NOT EXISTS idx_trips_household ON trips(household_id)")
	// The competitor the deal swaps away from: a line naming it is never
	// proof (Fable re-check item 2).
	addColumnIfNotExists(db, "trip_swaps", "competitor_product", "TEXT NOT NULL DEFAULT ''")
	// The units the receipt must show: a BOGO's two (ChatGPT re-check item 5).
	addColumnIfNotExists(db, "trip_swaps", "required_quantity", "INTEGER NOT NULL DEFAULT 1")

	// The stores row of the Store Mode choice, when one has that name.
	addColumnIfNotExists(db, "trips", "store_id", "INTEGER DEFAULT NULL")

	// One upload per image per trip and per household, alongside the existing
	// one per user. Rows saved before these columns carry NULL and are not
	// constrained, so the indexes build on any existing data.
	addColumnIfNotExists(db, "receipts", "trip_id", "INTEGER DEFAULT NULL")
	addColumnIfNotExists(db, "receipts", "household_id", "INTEGER DEFAULT NULL")
	createIndexIfNotExists(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_receipts_trip_hash_uniq
		ON receipts(trip_id, image_hash) WHERE trip_id IS NOT NULL`)
	createIndexIfNotExists(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_receipts_household_hash_uniq
		ON receipts(household_id, image_hash) WHERE household_id IS NOT NULL`)

	// line_proof marks a claim written by the verified-line matcher
	// (recordVerifiedClaim), priced and settled from its own line
	// (ProvenLine). A claim written before has 0 and keeps its status: owner
	// decision 2026-12-14, claims made before receipt proof shipped pay and
	// settle as before (hasPreProofClaim).
	addColumnIfNotExists(db, "swap_claims", "line_proof", "INTEGER NOT NULL DEFAULT 0")

	// Check-item review: which acceptance a line was flagged for, and whether
	// the shopper said yes.
	addColumnIfNotExists(db, "receipt_line_items", "review_swap_event_id", "INTEGER DEFAULT NULL")
	addColumnIfNotExists(db, "receipt_line_items", "shopper_confirmed", "INTEGER NOT NULL DEFAULT 0")

	// One upload per image (Gemini re-check item 1): each decoded image of a
	// receipt is claimed under the user's key and the household's key, so a
	// photo sent again, alone or among others, is the stored receipt.
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS receipt_images (
			owner_key  TEXT NOT NULL,
			image_hash TEXT NOT NULL,
			receipt_id INTEGER NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			PRIMARY KEY (owner_key, image_hash)
		)`); err != nil {
		return fmt.Errorf("creating receipt_images table: %w", err)
	}

	// The item a trial or fully_free accept added to the list (Gemini item
	// 2): clearing it snapshots the acceptance like its trigger item.
	addColumnIfNotExists(db, "swap_events", "added_item_id", "INTEGER DEFAULT NULL")
	// The household an acceptance was made in: one purchase pays once per
	// household even when a housemate leaves before any trip is saved
	// (samePurchaseClaimedSQL; ChatGPT final red-team item 4).
	addColumnIfNotExists(db, "swap_events", "household_id", "INTEGER DEFAULT NULL")
	// The verified claim a line is a further unit of (a BOGO's second box):
	// reserved in that claim's transaction, so no other claim uses it
	// (recordVerifiedClaim; ChatGPT final red-team item 2).
	addColumnIfNotExists(db, "receipt_line_items", "unit_of_claim_id", "INTEGER DEFAULT NULL")
	// The purchase's printed time (HH:MM, "" when none), the shopper's UTC
	// offset at accept, and the store an acceptance's trip pins it to (only
	// once its item was bought): a purchase proves a swap only on or after
	// the acceptance, in the shopper's local date and time (final review H, I).
	addColumnIfNotExists(db, "receipts", "transaction_time", "TEXT NOT NULL DEFAULT ''")
	addColumnIfNotExists(db, "swap_events", "utc_offset_minutes", "INTEGER DEFAULT NULL")
	addColumnIfNotExists(db, "trip_swaps", "store_name", "TEXT NOT NULL DEFAULT ''")
	// Open acceptances made before the household was recorded at accept get
	// the household their shopper is in at the deploy, once (final review C).
	// An acceptance still without one has an unknown household, and a
	// purchase someone already claimed withholds it (samePurchaseClaimedSQL).
	if err := runDataMigrationOnce(db, acceptanceHouseholdsMigration, `UPDATE swap_events se SET household_id = u.household_id
		FROM users u WHERE u.id = se.user_id AND se.action = 'accepted' AND se.household_id IS NULL
		  AND NOT EXISTS (SELECT 1 FROM swap_claims sc WHERE sc.swap_event_id = se.id AND sc.status = 'verified')`); err != nil {
		return fmt.Errorf("recording the household of open acceptances: %w", err)
	}

	// Photo captures: one per user and photo+text within a day (row 31).
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS photo_captures (
			user_id      TEXT NOT NULL REFERENCES users(id),
			capture_hash TEXT NOT NULL,
			created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			PRIMARY KEY (user_id, capture_hash)
		)`); err != nil {
		return fmt.Errorf("creating photo_captures table: %w", err)
	}
	return nil
}

// --- Matching -----------------------------------------------------------------

type matchVerdict int

const (
	matchNone   matchVerdict = iota // the line is not this product, or the receipt rules it out
	matchReview                     // probably this product, but not proven: ask the shopper
	matchProven                     // brand, product, pack size, store and date all match
)

func (v matchVerdict) String() string {
	return [...]string{"none", "review", "proven"}[v]
}

// swapCandidate is one acceptance a receipt may prove.
type swapCandidate struct {
	EventID, DealID int
	OwnerID         string // who gets the rebate
	Brand, Product  string // a trial's are its trial product's (dealProofProductSQL)
	Size            string
	Units           int       // units the receipt must show: a BOGO's two (dealProofUnitsSQL)
	Competitor      string    // the product the deal swaps away from
	StoreName       string    // the store its trip pins it to; "" when none
	AcceptedAt      time.Time // when it was accepted (UTC)
	AcceptOffset    int       // the shopper's UTC offset then, in minutes (0 when unknown)
	Deadline        time.Time
}

// lineCandidate is one receipt line.
type lineCandidate struct {
	ID               int
	PriceCents       int
	Quantity         int // units printed on the line
	RawText          string
	MatchedName      string
	ShopperConfirmed bool
	ReviewEventID    int
}

// receiptFacts are the receipt header fields the server extracted.
type receiptFacts struct {
	StoreName       string
	TransactionDate string   // YYYY-MM-DD, "" when unknown (canonicalReceiptDate)
	TransactionTime string   // HH:MM as printed, "" when none (canonicalReceiptTime)
	TotalCents      int      // 0 when unknown
	KnownBrands     []string // brand names the app knows (brands table)
}

// purchaseIdentified reports whether a receipt names its purchase: a
// canonical transaction date (canonicalReceiptDate) and a total. Without them
// one purchase photographed twice cannot be told from two, so the receipt
// proves nothing (ChatGPT re-checks: withhold rather than pay).
func purchaseIdentified(transactionDate string, totalCents int) bool {
	_, err := time.Parse("2006-01-02", transactionDate)
	return err == nil && totalCents > 0
}

// receiptDateLayouts are the ways a receipt prints its date.
var receiptDateLayouts = []string{"2006-01-02", "2006/01/02", "01/02/2006", "1/2/2006", "01/02/06", "1/2/06",
	"01-02-2006", "1-2-2006", "01-02-06", "Jan 2, 2006", "Jan 2 2006", "January 2, 2006", "2 Jan 2006"}

// canonicalReceiptDate turns the date the extraction read into YYYY-MM-DD,
// or "" when it is not a calendar date. A time printed after the date is
// read on its own (canonicalReceiptTime). The extraction stores only this,
// so the matcher, the duplicate check and the purchase lock all compare one
// form (final review A).
func canonicalReceiptDate(s string) string {
	s = strings.TrimSpace(s)
	candidates := []string{s}
	if f := strings.Fields(s); len(f) > 1 {
		candidates = append(candidates, f[0])
	}
	if len(s) > 10 {
		candidates = append(candidates, s[:10])
	}
	for _, c := range candidates {
		for _, layout := range receiptDateLayouts {
			if d, err := time.Parse(layout, c); err == nil {
				return d.Format("2006-01-02")
			}
		}
	}
	return ""
}

// receiptTimeLayouts are the ways a receipt prints its time.
var receiptTimeLayouts = []string{"15:04", "15:04:05", "3:04 PM", "3:04PM", "03:04 PM", "03:04PM", "3:04:05 PM", "3:04:05PM"}

// canonicalReceiptTime turns the time the extraction read into 24-hour
// HH:MM, or "" when none is printed or it cannot be read.
func canonicalReceiptTime(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	for _, layout := range receiptTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format("15:04")
		}
	}
	return ""
}

// condense lowercases s and keeps letters and digits only, so "Hellmann's
// Light Mayo" and "HELLMANNS LIGHT MAYO" compare equal.
func condense(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// words splits s into lowercase runs of letters and digits.
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	})
}

// abbreviates reports whether short is a receipt abbreviation of word: it
// starts with the same letter and its letters appear in word in order
// ("lt" for light, "mlk" for milk).
func abbreviates(short, word string) bool {
	if len(short) < 2 || len(short) > len(word) || short[0] != word[0] {
		return false
	}
	i := 0
	for j := 0; j < len(word) && i < len(short); j++ {
		if word[j] == short[i] {
			i++
		}
	}
	return i == len(short)
}

// spanNames reports whether text prints phrase whole: some run of its words,
// joined, is the phrase's letters and digits ("OAT MILK" or "OATMILK" for Oat
// Milk), never a part of a word ("GOAT MILK"; ChatGPT re-check item 4).
func spanNames(text, phrase string) bool {
	target := condense(phrase)
	if target == "" {
		return false
	}
	ws := words(text)
	for i := range ws {
		run := ""
		for j := i; j < len(ws) && len(run) < len(target); j++ {
			if run += ws[j]; run == target {
				return true
			}
		}
	}
	return false
}

// namesProduct reports whether text prints the product whole, alone or
// joined to its brand ("OATLYOATMILK").
func namesProduct(text, brand, product string) bool {
	return spanNames(text, product) || (condense(brand) != "" && spanNames(text, brand+" "+product))
}

// namesBrand reports whether text prints the brand whole, alone or joined to
// its product.
func namesBrand(text, brand, product string) bool {
	return condense(brand) != "" && (spanNames(text, brand) || spanNames(text, brand+" "+product))
}

// Product evidence on a printed line.
const (
	productAbsent  = iota // some product word is not on the line: a different product
	productAbbrev         // every product word is on the line, some abbreviated
	productPrinted        // the product name is printed in full
)

func productEvidence(raw, brand, product string) int {
	if condense(product) == "" {
		return productAbsent
	}
	if namesProduct(raw, brand, product) {
		return productPrinted
	}
	lineWords := words(raw)
	for _, pw := range words(product) {
		found := false
		for _, lw := range lineWords {
			if lw == pw || abbreviates(lw, pw) {
				found = true
				break
			}
		}
		if !found {
			return productAbsent
		}
	}
	return productAbbrev
}

// packSizeRe finds a quantity and unit ("64 fl oz", "18OZ", "12 CT"). The
// quantity must not follow another digit or a point, so "18OZ" never reads
// as 8 oz.
var packSizeRe = regexp.MustCompile(`(?i)(?:^|[^0-9.])(\d+(?:\.\d+)?)[\s-]*(fl\.?\s*oz|oz|lbs?|ct|count|pk|pack|kg|g|ml|l|gal|qt|pt)\b`)

type packSize struct{ qty, unit string }

func unitFamily(u string) string {
	u = strings.NewReplacer(" ", "", ".", "").Replace(strings.ToLower(u))
	switch u {
	case "floz", "oz":
		return "oz"
	case "lb", "lbs":
		return "lb"
	case "ct", "count", "pk", "pack":
		return "ct"
	}
	return u
}

func parsePackSizes(s string) []packSize {
	var out []packSize
	for _, m := range packSizeRe.FindAllStringSubmatch(s, -1) {
		f, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			continue
		}
		out = append(out, packSize{strconv.FormatFloat(f, 'f', -1, 64), unitFamily(m[2])})
	}
	return out
}

// Pack size evidence on a printed line.
const (
	sizeMatch    = iota // the deal's quantity and unit are printed
	sizeMissing         // no size of that unit is printed (or the deal's size is unreadable)
	sizeMismatch        // another quantity of the same unit is printed
)

func packSizeEvidence(raw, dealSize string) int {
	if strings.TrimSpace(dealSize) == "" {
		return sizeMatch
	}
	want := parsePackSizes(dealSize)
	if len(want) == 0 {
		return sizeMissing
	}
	verdict := sizeMissing
	for _, got := range parsePackSizes(raw) {
		if got.unit != want[0].unit {
			continue
		}
		if got.qty == want[0].qty {
			return sizeMatch
		}
		verdict = sizeMismatch
	}
	return verdict
}

// matchSwapLine decides whether line proves sw on a receipt with facts rc.
// score ranks proven pairs: the longer the product named, the more specific
// the match, so "Oat Milk Barista" claims its line before "Oat Milk" does.
//
// Proof is read from the printed line only. A contradiction is matchNone and
// nothing overrides it: an unpriced line, a receipt without its date or total
// (purchaseIdentified), neither brand nor product on the line, another pack
// size, another store, a date outside the window. Uncertain evidence is
// matchReview: brand only (product not printed), brand not printed, product
// abbreviated, pack size not printed, store unreadable. The shopper's
// explicit yes in the check-item review verifies an uncertain line, never a
// contradiction.
func matchSwapLine(sw swapCandidate, ln lineCandidate, rc receiptFacts) (matchVerdict, int) {
	if ln.PriceCents <= 0 || !purchaseIdentified(rc.TransactionDate, rc.TotalCents) {
		return matchNone, 0
	}
	// A line naming the competitor the deal swaps away from, or another
	// brand the app knows, is not this product, and no yes makes it one
	// (Fable re-check item 2).
	if lineNamesOtherBrand(ln.RawText, sw, rc.KnownBrands) {
		return matchNone, 0
	}
	// The server's own match (a list name or an abbreviation-database entry,
	// never a review label) counts as evidence once the shopper confirmed it:
	// "HLMNS MYO" confirmed as "Hellmanns Light Mayo" is that product. Until
	// then such a line is only in the check-item review.
	pe := productEvidence(ln.RawText, sw.Brand, sw.Product)
	if pe == productAbsent && ln.ShopperConfirmed && ln.ReviewEventID == 0 && confirmedNameNames(ln.MatchedName, sw.Brand, sw.Product) {
		pe = productAbbrev
	}
	brandOK := namesBrand(ln.RawText, sw.Brand, sw.Product)
	// A line with the brand but not the product is the shopper's call (owner
	// decision 2026-12-13, fully_free included): it goes to review and their
	// explicit yes verifies it. With neither, it is not this product.
	if pe == productAbsent && !brandOK {
		return matchNone, 0
	}
	size := packSizeEvidence(ln.RawText, sw.Size)
	if size == sizeMismatch {
		return matchNone, 0
	}
	uncertain := !brandOK || pe != productPrinted || size != sizeMatch

	// Store: no trip store means no evidence either way.
	if ts := condense(sw.StoreName); ts != "" {
		rs := condense(rc.StoreName)
		switch {
		case rs == "":
			uncertain = true
		case !strings.Contains(rs, ts) && !strings.Contains(ts, rs):
			return matchNone, 0
		}
	}

	// Date: on or after the acceptance in the shopper's local date and, when
	// the receipt prints its time, not before the minute of acceptance (owner
	// decision 2026-12-14, final review H); up to the day after the deadline.
	if !purchasedAfterAcceptance(sw, rc) {
		return matchNone, 0
	}

	score := len(condense(sw.Product))
	if !uncertain {
		return matchProven, score
	}
	// A shopper's yes counts for the acceptance the line was flagged for, or
	// for the server's own match when the line was never flagged.
	if ln.ShopperConfirmed && ln.ReviewEventID == sw.EventID {
		return matchProven, score
	}
	// A yes to the server's own match (never flagged for review) proves only
	// a swap whose brand and product that confirmed name both carry (Gemini
	// item 4): confirming "Oatly Chocolate Milk" proves no "Oatly Oat Milk".
	if ln.ShopperConfirmed && ln.ReviewEventID == 0 && confirmedNameNames(ln.MatchedName, sw.Brand, sw.Product) {
		return matchProven, score
	}
	return matchReview, 0
}

// lineNamesOtherBrand reports whether raw names the deal's competitor or a
// known brand other than the offer's, as whole words however they are spaced
// ("LA CROIX" is LaCroix; spanNames). A name inside the offer's own brand or
// product ("Oat" in "Oatly Oat Milk") never counts against it. The
// competitor the deal names counts at any length and even when it shares the
// offer's brand ("Acme Whole Milk" against Acme Organic Milk), and so does
// its brand word alone ("JIF CRMY PEANUT BUTTER") unless that is the offer's
// own brand; a known brand shorter than four letters is ignored ("All").
func lineNamesOtherBrand(raw string, sw swapCandidate, known []string) bool {
	offer := condense(sw.Brand + " " + sw.Product)
	ob := condense(sw.Brand)
	names := func(name string, minLetters int, ownBrandToo bool) bool {
		c := condense(name)
		if c == "" || len(c) < minLetters || strings.Contains(offer, c) ||
			(!ownBrandToo && ob != "" && strings.Contains(c, ob)) {
			return false
		}
		return spanNames(raw, name)
	}
	if comp := strings.TrimSpace(sw.Competitor); comp != "" {
		if names(comp, 1, true) {
			return true
		}
		if ws := words(comp); len(ws) > 1 && names(ws[0], 1, false) {
			return true
		}
	}
	for _, b := range known {
		if names(b, 4, false) {
			return true
		}
	}
	return false
}

// confirmedNameNames reports whether a confirmed name carries the swap's
// product whole and, when the deal has one, its brand.
func confirmedNameNames(name, brand, product string) bool {
	return namesProduct(name, brand, product) && (condense(brand) == "" || namesBrand(name, brand, product))
}

func truncDay(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// acceptOffsetMinutes is the UTC offset an accept request sent, in minutes
// east of UTC, or nil (stored NULL, read as UTC) when it sent none or one no
// place on Earth uses (beyond 14 hours either way).
func acceptOffsetMinutes(v *int) interface{} {
	if v == nil || *v < -14*60 || *v > 14*60 {
		return nil
	}
	return *v
}

// purchasedAfterAcceptance reports whether the receipt's purchase (a
// canonical date, see purchaseIdentified) falls on or after sw's acceptance
// in the shopper's local date (their UTC offset at accept; UTC when unknown),
// no earlier than its minute when the receipt prints a time, and no later
// than the day after the deadline.
func purchasedAfterAcceptance(sw swapCandidate, rc receiptFacts) bool {
	d, err := time.Parse("2006-01-02", rc.TransactionDate)
	if err != nil {
		return false
	}
	accepted := sw.AcceptedAt.UTC().Add(time.Duration(sw.AcceptOffset) * time.Minute)
	acceptDay := truncDay(accepted)
	if d.Before(acceptDay) || d.After(truncDay(sw.Deadline).AddDate(0, 0, 1)) {
		return false
	}
	if t, err := time.Parse("15:04", rc.TransactionTime); err == nil && d.Equal(acceptDay) {
		return t.Hour()*60+t.Minute() >= accepted.Hour()*60+accepted.Minute()
	}
	return true
}

// --- Trips --------------------------------------------------------------------

// tripHousehold returns userID's household id (0 for none) and its members
// (just userID when there is no household).
func tripHousehold(db dbExecer, userID string) (int64, []string) {
	hh := getUserHouseholdID(db, userID)
	members, _ := getHouseholdUserIDs(db, userID)
	if len(members) == 0 {
		members = []string{userID}
	}
	return hh, members
}

// inArgs is the placeholders and args of an IN list of values.
func inArgs[T any](values []T) (string, []interface{}) {
	args := make([]interface{}, len(values))
	for i, v := range values {
		args[i] = v
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(values)), ","), args
}

// acceptanceDeadlineSQL is when acceptance se of deal bd must have its
// receipt: its brand hold's expiry when it has one, the window the shopper
// was shown (swapReceiptWindow), else that window computed: 24 hours for
// fully_free, the deal's grace days (seven by default) otherwise (final
// review G).
func acceptanceDeadlineSQL(se, bd string) string {
	return `COALESCE((SELECT dh.hold_expires_at FROM brand_transactions dh WHERE dh.swap_event_id = ` + se + `.id AND dh.type = 'rebate_hold'),
		` + se + `.created_at + CASE WHEN ` + bd + `.deal_type = 'fully_free' THEN make_interval(secs => ` + strconv.Itoa(int(fullyFreeReservationTTL.Seconds())) + `)
		ELSE make_interval(days => ` + receiptGraceDaysSQL(bd+".receipt_grace_days") + `) END)`
}

// openAcceptanceSQL is true for accepted swap se of deal bd that is inside
// its receipt window and not proven yet, of an account not being deleted,
// with no rebate that ended or was paid.
var openAcceptanceSQL = `se.action = 'accepted'
	AND ` + acceptanceDeadlineSQL("se", "bd") + ` >= NOW()
	AND NOT EXISTS (SELECT 1 FROM swap_claims sc WHERE sc.swap_event_id = se.id AND sc.status = 'verified')
	AND NOT EXISTS (SELECT 1 FROM account_deletions oad WHERE oad.user_id = se.user_id)
	AND NOT EXISTS (SELECT 1 FROM swap_rebates osr WHERE osr.swap_event_id = se.id AND osr.status IN ('ended', 'paid', 'issued'))`

// What a receipt must show to prove an acceptance of the deal aliased a
// (ChatGPT re-check item 5): a trial's trial product and size, what its
// accept put on the list, and any other deal's offer product and size; and
// the units, a BOGO's quantity (at least two, as its accept puts on the list)
// and one otherwise.
func dealIsTrialSQL(a string) string {
	return `(` + a + `.deal_type = 'trial' AND btrim(` + a + `.trial_product_name) <> '')`
}

func dealProofProductSQL(a string) string {
	return `(CASE WHEN ` + dealIsTrialSQL(a) + ` THEN ` + a + `.trial_product_name ELSE ` + a + `.offer_product END)`
}

func dealProofSizeSQL(a string) string {
	return `(CASE WHEN ` + dealIsTrialSQL(a) + ` THEN ` + a + `.trial_size ELSE ` + a + `.offer_size END)`
}

func dealProofUnitsSQL(a string) string {
	return `(CASE WHEN ` + a + `.deal_type = 'bogo' THEN GREATEST(` + a + `.quantity_offered, 2) ELSE 1 END)`
}

// tripSwapColumns are a trip_swaps row's columns, and tripSwapValuesSQL
// their values for acceptance se of deal bd in trip tripExpr: the terms a
// receipt must match, as accepted, and the deadline.
const tripSwapColumns = `trip_id, swap_event_id, deal_id, rebate_user_id, offer_brand, offer_product, offer_size, accepted_at, deadline,
	competitor_product, required_quantity`

func tripSwapValuesSQL(tripExpr string) string {
	return tripExpr + `, se.id, se.deal_id, se.user_id, bd.offer_brand, ` + dealProofProductSQL("bd") + `, ` + dealProofSizeSQL("bd") + `, se.created_at,
		` + acceptanceDeadlineSQL("se", "bd") + `, COALESCE(bd.competitor_product, ''), ` + dealProofUnitsSQL("bd")
}

// insertTripSwapsSQL saves into trip ? (its first placeholder) the open
// acceptances matching where (conditions on se and bd, whose placeholders
// follow). An acceptance already in a trip stays in that one.
func insertTripSwapsSQL(where string) string {
	return `INSERT INTO trip_swaps (` + tripSwapColumns + `)
		SELECT ` + tripSwapValuesSQL("?") + `
		FROM swap_events se JOIN brand_deals bd ON bd.id = se.deal_id
		WHERE ` + openAcceptanceSQL + ` AND ` + where + `
		ON CONFLICT (swap_event_id) DO NOTHING`
}

// orphanAcceptanceSQL is true for acceptance se when it is in no trip and
// its list items are gone: it was cleared before trips existed.
const orphanAcceptanceSQL = `NOT EXISTS (SELECT 1 FROM trip_swaps ots WHERE ots.swap_event_id = se.id)
	AND NOT EXISTS (SELECT 1 FROM list_items li WHERE li.id = se.item_id OR li.id = se.added_item_id)`

// snapshotTripTx saves, inside tx, a trip holding the household's accepted
// swaps on the list items itemIDs: those not in a trip yet, not proven and
// not past their deadline. It returns the new trip's id, or 0 when there was
// nothing to save (no trip row is left behind). Run it in the same
// transaction that removes those items, so an acceptance is snapshotted
// exactly when its item leaves the list, and a failed clear saves nothing.
// Only the swaps on boughtIDs (items checked off) are pinned to the trip's
// store: a swap not bought yet may be bought elsewhere (final review I).
func snapshotTripTx(tx dbExecer, userID string, itemIDs, boughtIDs []int) (int, error) {
	if len(itemIDs) == 0 {
		return 0, nil
	}
	hh, members := tripHousehold(tx, userID)
	memberIn, memberArgs := inArgs(members)
	itemIn, itemArgs := inArgs(itemIDs)

	// The store is the one the household chose in Store Mode
	// (householdSelectedStore), when chosen in the last day; otherwise none,
	// and matchSwapLine skips the store check for this trip.
	storeName, storeID := tripStore(tx, hh)
	var tripID int
	if err := tx.QueryRow("INSERT INTO trips (user_id, household_id, store_name, store_id) VALUES (?, NULLIF(?, 0), ?, NULLIF(?, 0)) RETURNING id",
		userID, hh, storeName, storeID).Scan(&tripID); err != nil {
		return 0, err
	}
	args := append(append(append([]interface{}{tripID}, memberArgs...), itemArgs...), itemArgs...)
	res, err := tx.Exec(insertTripSwapsSQL(`se.user_id IN (`+memberIn+`) AND (se.item_id IN (`+itemIn+`) OR se.added_item_id IN (`+itemIn+`))`), args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n == 0 {
		if _, err := tx.Exec("DELETE FROM trips WHERE id = ?", tripID); err != nil {
			return 0, err
		}
		return 0, nil
	}
	if storeName != "" && len(boughtIDs) > 0 {
		boughtIn, boughtArgs := inArgs(boughtIDs)
		if _, err := tx.Exec(`UPDATE trip_swaps SET store_name = ? WHERE trip_id = ? AND swap_event_id IN
			(SELECT id FROM swap_events WHERE item_id IN (`+boughtIn+`) OR added_item_id IN (`+boughtIn+`))`,
			append(append([]interface{}{storeName, tripID}, boughtArgs...), boughtArgs...)...); err != nil {
			return 0, err
		}
	}
	return tripID, nil
}

// tripStore is the store a trip snapshotted now happened at: the
// household's Store Mode choice if it was made in the last day (an older
// choice says nothing about this trip, and a wrong store would refuse the
// receipt), else none.
func tripStore(q dbExecer, householdID int64) (string, int64) {
	if householdID <= 0 {
		return "", 0
	}
	var fresh bool
	if err := q.QueryRow("SELECT store_set_at > NOW() - INTERVAL '1 day' FROM households WHERE id = ? AND store_set_at IS NOT NULL",
		householdID).Scan(&fresh); err != nil || !fresh {
		return "", 0
	}
	return householdSelectedStore(q, householdID)
}

// currentTripFor returns the trip a receipt scanned now proves: the
// household's accepted swaps on items still on the list are snapshotted
// first (the shopper scanned before clearing), otherwise the household's
// latest trip. A household that has never saved a trip gets an empty one, so
// every new receipt names a trip and is never matched against acceptances
// outside it. The household is read under its users locks (final review F).
func currentTripFor(db *PGDB, userID string) (int, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := lockHouseholdUsers(tx, userID); err != nil {
		return 0, err
	}
	hh, members := tripHousehold(tx, userID)
	memberIn, memberArgs := inArgs(members)

	var itemIDs, bought []int
	rows, err := tx.Query("SELECT id, checked FROM list_items WHERE user_id IN ("+memberIn+")", memberArgs...)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var id, checked int
		if err := rows.Scan(&id, &checked); err != nil {
			rows.Close()
			return 0, err
		}
		itemIDs = append(itemIDs, id)
		if checked == 1 {
			bought = append(bought, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	tripID, err := snapshotTripTx(tx, userID, itemIDs, bought)
	if err != nil {
		return 0, err
	}
	if tripID == 0 {
		err = tx.QueryRow(`SELECT id FROM trips WHERE `+visibleTripSQL+` ORDER BY id DESC LIMIT 1`,
			userID, userID, userID).Scan(&tripID)
		if err == sql.ErrNoRows {
			err = tx.QueryRow("INSERT INTO trips (user_id, household_id) VALUES (?, NULLIF(?, 0)) RETURNING id",
				userID, hh).Scan(&tripID)
		}
		if err != nil {
			return 0, err
		}
	}
	return tripID, tx.Commit()
}

// visibleTripSQL selects trips userID may use now (two ? for userID): a
// household trip only while userID is in that household today, a personal
// trip only by the user who saved it and only while it is still personal.
//
// A trip holding the caller's own acceptances is always visible to them
// (Gemini item 5): joining or leaving a household never strands their own
// rebates. Three ? for userID.
const visibleTripSQL = `((household_id IS NOT NULL AND household_id = (SELECT household_id FROM users WHERE id = ?))
	OR (household_id IS NULL AND user_id = ?)
	OR EXISTS (SELECT 1 FROM trip_swaps vts WHERE vts.trip_id = trips.id AND vts.rebate_user_id = ?))`

// clearListSavingTrip deletes the household's whole list and, in the same
// transaction, saves the trip for the accepted swaps on the deleted items.
func (s *Server) clearListSavingTrip(userID string) error {
	_, err := s.deleteListItemsSavingTrip(userID, "TRUE")
	return err
}

// condenseSQL is condense in SQL: col lowercased, letters and digits only.
func condenseSQL(col string) string {
	return "regexp_replace(lower(" + col + "), '[^a-z0-9]', '', 'g')"
}

// tripHouseholdSQL is the household of the trip holding acceptance ev, NULL
// when it is in no trip or the trip has no household.
func tripHouseholdSQL(ev string) string {
	return `(SELECT th.household_id FROM trip_swaps ths JOIN trips th ON th.id = ths.trip_id WHERE ths.swap_event_id = ` + ev + `)`
}

// claimHouseholdsSQL lists the households a claim's purchase belongs to: the
// one its receipt (alias r) was sent in, the one its acceptance's (swap
// event alias e) trip was saved in, and the one that acceptance was made in.
func claimHouseholdsSQL(r, e string) []string {
	return []string{r + ".household_id", tripHouseholdSQL(e + ".id"), e + ".household_id"}
}

// offerKeySQL is the offer acceptance e claims, letters and digits only:
// its brand and the product a receipt must show, as accepted (trip_swaps)
// or else as the deal states them.
func offerKeySQL(e string) string {
	return `(SELECT ` + condenseSQL("COALESCE(okt.offer_brand, okd.offer_brand) || COALESCE(okt.offer_product, "+dealProofProductSQL("okd")+")") + `
		FROM brand_deals okd LEFT JOIN trip_swaps okt ON okt.swap_event_id = ` + e + `.id WHERE okd.id = ` + e + `.deal_id)`
}

// samePurchaseClaimedSQL is true when receipt receiptExpr, offered as proof
// of acceptance eventExpr, is a purchase already claimed (Fable re-check
// item 1): another receipt of the same canonical purchase date and total
// holds a verified claim for the same offer (the same deal, or the same
// brand and product, offerKeySQL), and the two claims share a scanner or a
// household (claimHouseholdsSQL). The purchase is named by those facts, never
// by the line text and price a model read, which differ between two photos
// of one paper receipt (final review A). A housemate who leaves, before or
// after a trip is saved and before or after the household claims, cannot
// claim the household's purchase again. A receipt or an acceptance whose
// household is unknown might be anyone's, so it shares one with every claim,
// and a claimed receipt whose total is gone (a purged account's) is matched
// on its date alone: either way withheld rather than paid. Two households may
// each claim one paper receipt (Andy decides). Placeholders, in order:
// receipt, acceptance. Run it after lockPurchaseClaims.
func samePurchaseClaimedSQL(receiptExpr, eventExpr string) string {
	theirs := strings.Join(claimHouseholdsSQL("orr", "oe"), ", ")
	var shared []string
	for _, mine := range claimHouseholdsSQL("nr", "ne") {
		shared = append(shared, mine+" IN ("+theirs+")")
	}
	return `EXISTS (SELECT 1 FROM receipts nr JOIN swap_events ne ON nr.id = ` + receiptExpr + ` AND ne.id = ` + eventExpr + `
		JOIN receipts orr ON orr.id <> nr.id AND orr.transaction_date = nr.transaction_date
		  AND (orr.total_cents = nr.total_cents OR orr.total_cents = 0)
		JOIN swap_claims oc ON oc.receipt_id = orr.id AND oc.status = 'verified'
		LEFT JOIN swap_events oe ON oe.id = oc.swap_event_id
		WHERE (oc.deal_id = ne.deal_id OR ` + offerKeySQL("oe") + ` = ` + offerKeySQL("ne") + `)
		  AND (orr.user_id = nr.user_id OR orr.household_id IS NULL OR nr.household_id IS NULL
		       OR oe.household_id IS NULL OR ne.household_id IS NULL
		       OR ` + strings.Join(shared, " OR ") + `))`
}

// reserveClaimUnits reserves for claimID, inside tx, the further lines a BOGO
// counts as units (unitLines, each of which proved the product itself) and
// rechecks that the claim's lines show the units its acceptance needs
// (ChatGPT final red-team item 2). Each further line must be on the receipt,
// priced, not rejected, and back no verified claim; the claim locked every
// line in id order first (lockClaimParties), and one conditional UPDATE
// reserves it, so two claims never count one box. false means write no
// claim.
func reserveClaimUnits(tx dbExecer, claimID, swapEventID, lineItemID int, unitLineIDs []int) (bool, error) {
	for _, id := range unitLineIDs {
		res, err := tx.Exec(`UPDATE receipt_line_items u SET unit_of_claim_id = ?
			FROM receipt_line_items p
			WHERE u.id = ? AND p.id = ? AND u.id <> p.id AND u.receipt_id = p.receipt_id
			  AND u.price_cents > 0 AND u.confidence <> 'rejected' AND NOT `+lineSpentSQL("u"),
			claimID, id, lineItemID)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return false, err
		}
	}
	var shown, need int
	if err := tx.QueryRow(`SELECT COALESCE(SUM(GREATEST(quantity, 1)), 0) FROM receipt_line_items WHERE id = ? OR unit_of_claim_id = ?`,
		lineItemID, claimID).Scan(&shown); err != nil {
		return false, err
	}
	if err := tx.QueryRow(`SELECT COALESCE((SELECT required_quantity FROM trip_swaps WHERE swap_event_id = ?),
			(SELECT `+dealProofUnitsSQL("bd")+` FROM swap_events se JOIN brand_deals bd ON bd.id = se.deal_id WHERE se.id = ?), 1)`,
		swapEventID, swapEventID).Scan(&need); err != nil {
		return false, err
	}
	return shown >= need, nil
}

// lockPurchaseClaims makes, inside tx, claims on one purchase (the
// receipt's canonical date and total) take turns, so two photos of one
// receipt proven at the same moment cannot both find no claim
// (samePurchaseClaimedSQL). Take it before any other lock of the claim.
func lockPurchaseClaims(tx dbExecer, receiptID int) error {
	_, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('purchase:' || transaction_date || ':' || total_cents))
		FROM receipts WHERE id = ?`, receiptID)
	return err
}

// deleteListItemsSavingTrip deletes the household's list items matching
// itemCond (with its args) and, in the same transaction, saves the trip for
// the accepted swaps on them, so a swipe delete or Penny's "remove" never
// strands a rebate (Fable re-check item 5). The household is read after its
// users rows are locked (final review F), so a shopper who has just left
// deletes nothing of a former housemate's. Returns the rows deleted.
func (s *Server) deleteListItemsSavingTrip(userID, itemCond string, args ...interface{}) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Household users before list items, the order clear, accept and
	// check-off take, so a delete never holds an item while it waits for a
	// users row a clear holds (ChatGPT re-check item 7).
	if err := lockHouseholdUsers(tx, userID); err != nil {
		return 0, err
	}
	whereClause, whereArgs := householdItemsWhereClause(tx, userID)
	rows, err := tx.Query("DELETE FROM list_items WHERE ("+itemCond+") AND "+whereClause+" RETURNING id, checked",
		append(append([]interface{}{}, args...), whereArgs...)...)
	if err != nil {
		return 0, err
	}
	var ids, bought []int
	for rows.Next() {
		var id, checked int
		if err := rows.Scan(&id, &checked); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
		if checked == 1 {
			bought = append(bought, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if _, err := snapshotTripTx(tx, userID, ids, bought); err != nil {
		return 0, err
	}
	return len(ids), tx.Commit()
}

// backfillOrphanAcceptances puts into a trip, once at the deploy, every open
// acceptance that is in none and whose list items are gone (cleared before
// trips existed), one trip per rebate owner. The trip records no household:
// nobody knows which household the shopping was for, so only its owner may
// prove it (final review C). Open excludes deleted accounts and ended
// rebates (openAcceptanceSQL).
func (s *Server) backfillOrphanAcceptances() {
	orphans := `FROM swap_events se JOIN brand_deals bd ON bd.id = se.deal_id WHERE ` + openAcceptanceSQL + ` AND ` + orphanAcceptanceSQL
	if err := runDataMigrationOnce(s.db.DB, orphanAcceptanceTripsMigration, `WITH owners AS (
			INSERT INTO trips (user_id, household_id) SELECT DISTINCT se.user_id, NULL::integer `+orphans+`
			RETURNING id, user_id)
		INSERT INTO trip_swaps (`+tripSwapColumns+`)
		SELECT `+tripSwapValuesSQL("owners.id")+` `+strings.Replace(orphans, "WHERE ", "JOIN owners ON owners.user_id = se.user_id WHERE ", 1)+`
		ON CONFLICT (swap_event_id) DO NOTHING`); err != nil {
		log.Printf("[trips] orphan acceptance backfill failed: %v", err)
	}
}

// tripVisibleTo reports whether userID may use tripID now.
func tripVisibleTo(db dbExecer, tripID int, userID string) bool {
	var ok int
	err := db.QueryRow(`SELECT 1 FROM trips WHERE id = ? AND `+visibleTripSQL, tripID, userID, userID, userID).Scan(&ok)
	return err == nil
}

// claimableSwaps returns the acceptances receiptID can prove for scannerID.
// For a receipt on a trip: every open acceptance in any trip that is the
// scanner's own (whichever household that trip was saved in), or a
// housemate's on a trip of the household the receipt was sent in, which both
// are still in (ChatGPT re-check item 3: an old receipt read again after its
// scanner joined another household proves nothing of the new one), accepted
// before the receipt arrived and not past its deadline then (Gemini re-check
// items 3 and 5). A device's trip id is never the only trip looked at, so
// clearing twice or a newer snapshot never strands an earlier trip's
// rebates. Only a receipt saved before trips has no trip; it may prove the
// scanner's own unproven acceptances.
func claimableSwaps(db dbExecer, receiptID int, scannerID string) ([]swapCandidate, error) {
	// Only a receipt with no trip at all (trip_id IS NULL) is one saved
	// before trips (Fable re-check item 3): any trip id, even a bad one,
	// goes through the trip path.
	var tripID sql.NullInt64
	if err := db.QueryRow("SELECT trip_id FROM receipts WHERE id = ? AND user_id = ?", receiptID, scannerID).Scan(&tripID); err != nil {
		return nil, err
	}
	// The acceptance's moment in UTC, its shopper's offset then and its
	// deadline's day: purchasedAfterAcceptance reads them.
	const acceptedCols = `to_char(%s AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS'), COALESCE(se.utc_offset_minutes, 0),
		to_char(%s AT TIME ZONE 'UTC', 'YYYY-MM-DD')`
	var rows *sql.Rows
	var err error
	if tripID.Valid {
		rows, err = db.Query(`SELECT ts.swap_event_id, ts.deal_id, ts.rebate_user_id, ts.offer_brand, ts.offer_product, ts.offer_size,
				ts.required_quantity, ts.competitor_product, ts.store_name, `+fmt.Sprintf(acceptedCols, "ts.accepted_at", "ts.deadline")+`
			FROM trip_swaps ts JOIN trips t ON t.id = ts.trip_id
			JOIN swap_events se ON se.id = ts.swap_event_id
			JOIN receipts r ON r.id = ?
			WHERE (ts.rebate_user_id = ?
			       OR (t.household_id IS NOT NULL
			           AND t.household_id = r.household_id
			           AND t.household_id = (SELECT household_id FROM users WHERE id = ?)
			           AND t.household_id = (SELECT household_id FROM users u WHERE u.id = ts.rebate_user_id)))
			  AND ts.accepted_at <= `+receiptArrivalSQL("r")+`
			  AND ts.deadline + INTERVAL '1 day' >= `+receiptArrivalSQL("r")+`
			  AND NOT EXISTS (SELECT 1 FROM swap_claims sc WHERE sc.swap_event_id = ts.swap_event_id AND sc.status = 'verified')
			ORDER BY ts.swap_event_id`, receiptID, scannerID, scannerID)
	} else {
		rows, err = db.Query(`SELECT se.id, se.deal_id, se.user_id, bd.offer_brand, `+dealProofProductSQL("bd")+`, `+dealProofSizeSQL("bd")+`,
				`+dealProofUnitsSQL("bd")+`, COALESCE(bd.competitor_product, ''), '',
				`+fmt.Sprintf(acceptedCols, "se.created_at", "("+acceptanceDeadlineSQL("se", "bd")+")")+`
			FROM swap_events se JOIN brand_deals bd ON bd.id = se.deal_id
			WHERE se.user_id = ? AND se.action = 'accepted'
			  AND NOT EXISTS (SELECT 1 FROM swap_claims sc WHERE sc.swap_event_id = se.id AND sc.status = 'verified')
			ORDER BY se.id`, scannerID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []swapCandidate
	for rows.Next() {
		var c swapCandidate
		var accepted, deadline string
		if err := rows.Scan(&c.EventID, &c.DealID, &c.OwnerID, &c.Brand, &c.Product, &c.Size, &c.Units, &c.Competitor, &c.StoreName,
			&accepted, &c.AcceptOffset, &deadline); err != nil {
			return nil, err
		}
		c.AcceptedAt, _ = time.Parse("2006-01-02T15:04:05", accepted)
		c.Deadline, _ = time.Parse("2006-01-02", deadline)
		out = append(out, c)
	}
	return out, rows.Err()
}

// assignment is one acceptance proven by one line, and for a BOGO the
// further lines whose units it spends (their ids).
type assignment struct {
	swap  swapCandidate
	line  lineCandidate
	units []int
}

// lineUnits is how many units a line shows: its printed quantity, at least one.
func lineUnits(l lineCandidate) int {
	if l.Quantity < 1 {
		return 1
	}
	return l.Quantity
}

// unitLines returns the lines an acceptance that needs `need` units spends
// with line li: li itself and, while its units fall short, the next lines
// not in used that prove the acceptance on their own (proves: brand,
// product, pack size, every rule matchSwapLine applies), as a BOGO's second
// box does. A line of another size ("1.5 OZ" for "15 OZ") is not a unit
// (final review D). ok is false when the receipt shows fewer units (ChatGPT
// re-check item 5). The claim reserves the further lines in its own
// transaction (recordVerifiedClaim), so no other claim counts them again.
func unitLines(lines []lineCandidate, li, need int, used map[int]bool, proves func(lj int) bool) (spent []int, ok bool) {
	spent, units := []int{li}, lineUnits(lines[li])
	for lj := range lines {
		if units >= need {
			break
		}
		if lj == li || used[lj] || !proves(lj) {
			continue
		}
		spent = append(spent, lj)
		units += lineUnits(lines[lj])
	}
	return spent, units >= need
}

// assignLines pairs acceptances with distinct proven lines, most specific
// product first, each spending as many lines as its units need (unitLines),
// and lists the lines to send to review for acceptances left unproven (one
// line each, never a line already used or flagged).
func assignLines(swaps []swapCandidate, lines []lineCandidate, rc receiptFacts) (proven []assignment, review []assignment) {
	type pair struct {
		si, li, score int
	}
	var pairs []pair
	verdicts := make(map[[2]int]matchVerdict)
	for si, sw := range swaps {
		for li, ln := range lines {
			v, score := matchSwapLine(sw, ln, rc)
			verdicts[[2]int{si, li}] = v
			if v == matchProven {
				pairs = append(pairs, pair{si, li, score})
			}
		}
	}
	sort.SliceStable(pairs, func(a, b int) bool {
		if pairs[a].score != pairs[b].score {
			return pairs[a].score > pairs[b].score
		}
		if pairs[a].si != pairs[b].si {
			return pairs[a].si < pairs[b].si
		}
		return pairs[a].li < pairs[b].li
	})
	usedSwap, usedLine := map[int]bool{}, map[int]bool{}
	for _, p := range pairs {
		if usedSwap[p.si] || usedLine[p.li] {
			continue
		}
		si := p.si
		spent, ok := unitLines(lines, p.li, swaps[si].Units, usedLine, func(lj int) bool { return verdicts[[2]int{si, lj}] == matchProven })
		if !ok {
			continue // fewer units than the deal needs: a BOGO's one box
		}
		usedSwap[p.si] = true
		var units []int
		for _, li := range spent {
			usedLine[li] = true
			if li != p.li {
				units = append(units, lines[li].ID)
			}
		}
		proven = append(proven, assignment{swaps[p.si], lines[p.li], units})
	}
	for si, sw := range swaps {
		if usedSwap[si] {
			continue
		}
		for li, ln := range lines {
			if usedLine[li] || ln.ReviewEventID != 0 || ln.ShopperConfirmed {
				continue
			}
			if verdicts[[2]int{si, li}] == matchReview {
				usedLine[li] = true
				review = append(review, assignment{swap: sw, line: ln})
				break
			}
		}
	}
	return proven, review
}

// --- Proven line: the result the money ledger settles from ------------------

// ProvenLine is the receipt line that proves acceptance SwapEventID: the
// verified claim, its line and that line's price. Settlement pays from
// PriceCents and nothing else on the receipt.
type ProvenLine struct {
	ClaimID       int
	SwapEventID   int
	DealID        int
	ReceiptID     int
	LineItemID    int
	UserID        string // who gets the rebate
	PriceCents    int
	RawText       string // the printed line, for a settlement-time recheck
	Confirmed     bool   // the shopper said yes to this line
	MatchedName   string // the name the shopper said yes to
	ReviewEventID int    // the acceptance the line was flagged for, 0 if none
}

// stillNames reports whether the proven line still names the offer: the
// brand or the product is printed on it, the shopper confirmed it for this
// acceptance in review, or confirmed a server match naming brand and product.
// Settlement rechecks this before any money moves.
func (p ProvenLine) stillNames(offerBrand, offerProduct string) bool {
	if p.Confirmed && ((p.ReviewEventID != 0 && p.ReviewEventID == p.SwapEventID) ||
		(p.ReviewEventID == 0 && confirmedNameNames(p.MatchedName, offerBrand, offerProduct))) {
		return true
	}
	return namesBrand(p.RawText, offerBrand, offerProduct) || productEvidence(p.RawText, offerBrand, offerProduct) != productAbsent
}

// provenLineForAcceptance returns the proven line for swapEventID, or false
// when there is none. Only a claim written by the verified-line path counts
// (line_proof = 1), and only while its line is positive-priced and not
// rejected by the shopper. A claim saved before that path existed is priced
// and settled as before instead (hasPreProofClaim, preProofReceiptPrice).
func provenLineForAcceptance(db dbExecer, swapEventID int) (ProvenLine, bool, error) {
	var p ProvenLine
	err := db.QueryRow(`SELECT sc.id, sc.swap_event_id, sc.deal_id, sc.receipt_id, rli.id, sc.user_id, rli.price_cents,
		       rli.raw_text, rli.shopper_confirmed = 1, rli.matched_name, COALESCE(rli.review_swap_event_id, 0)
		FROM swap_claims sc JOIN receipt_line_items rli ON rli.id = sc.line_item_id AND rli.receipt_id = sc.receipt_id
		WHERE sc.swap_event_id = ? AND sc.status = 'verified' AND sc.line_proof = 1
		  AND rli.price_cents > 0 AND rli.confidence <> 'rejected'`, swapEventID).
		Scan(&p.ClaimID, &p.SwapEventID, &p.DealID, &p.ReceiptID, &p.LineItemID, &p.UserID, &p.PriceCents, &p.RawText, &p.Confirmed, &p.MatchedName, &p.ReviewEventID)
	if err == sql.ErrNoRows {
		return ProvenLine{}, false, nil
	}
	if err != nil {
		return ProvenLine{}, false, err
	}
	return p, true, nil
}

// hasPreProofClaim reports whether swapEventID's verified claim was made
// before receipt proof shipped (line_proof = 0). Owner decision 2026-12-14:
// such a claim pays and settles as before, with no line proof.
func hasPreProofClaim(q dbExecer, swapEventID int) (bool, error) {
	var pre bool
	err := q.QueryRow("SELECT EXISTS (SELECT 1 FROM swap_claims WHERE swap_event_id = ? AND status = 'verified' AND line_proof = 0)",
		swapEventID).Scan(&pre)
	return pre, err
}

// lockProvenLine locks, inside tx, the line that proves swapEventID and
// returns its price. It is the in-transaction recheck every money move makes
// (PR 160 re-review item 3): rejection locks the same line row, so a line
// rejected before this lock proves nothing, and one rejected after it waits
// for the money move to commit and is then refused as settled.
func lockProvenLine(tx dbExecer, swapEventID int) (int, bool, error) {
	var price int
	err := tx.QueryRow(`SELECT rli.price_cents FROM swap_claims sc
		JOIN receipt_line_items rli ON rli.id = sc.line_item_id AND rli.receipt_id = sc.receipt_id
		WHERE sc.swap_event_id = ? AND sc.status = 'verified' AND sc.line_proof = 1
		  AND rli.price_cents > 0 AND rli.confidence <> 'rejected'
		FOR UPDATE OF rli`, swapEventID).Scan(&price)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return price, true, nil
}

// lockClaimParties locks, inside tx, the receipt's scanner and the
// acceptance's owner (users rows, in id order, so leaving a household waits)
// and rechecks that the scanner may prove this acceptance now (PR 160
// re-review item 4): their own acceptance, or one on a trip of the household
// the receipt was sent in, which both are still in (ChatGPT re-check item 3).
// It also locks the claim's line and its further units in one statement, in
// id order like a confirm (final review F), and rechecks the line is priced
// and not rejected (item 3), and that the receipt names its purchase
// (purchaseIdentified). The users rows are locked FOR NO KEY UPDATE: a join
// or leave still waits, a trip's foreign key does not. false means write no
// claim.
func lockClaimParties(tx dbExecer, receiptID, swapEventID int, ownerID string, lineItemID int, unitLineIDs []int) (bool, error) {
	var scanner, purchaseDate string
	var tripID, receiptHH sql.NullInt64
	var totalCents int
	if err := tx.QueryRow("SELECT user_id, trip_id, household_id, transaction_date, total_cents FROM receipts WHERE id = ?", receiptID).
		Scan(&scanner, &tripID, &receiptHH, &purchaseDate, &totalCents); err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, err
	}
	if !purchaseIdentified(purchaseDate, totalCents) {
		return false, nil
	}
	ids := []string{scanner}
	if ownerID != scanner {
		ids = append(ids, ownerID)
	}
	sort.Strings(ids)
	in, args := inArgs(ids)
	rows, err := tx.Query("SELECT id, COALESCE(household_id, 0) FROM users WHERE id IN ("+in+") ORDER BY id FOR NO KEY UPDATE", args...)
	if err != nil {
		return false, err
	}
	households := map[string]int{}
	for rows.Next() {
		var id string
		var hh int
		if err := rows.Scan(&id, &hh); err != nil {
			rows.Close()
			return false, err
		}
		households[id] = hh
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	if len(households) != len(ids) {
		return false, nil
	}

	lineIn, lineArgs := inArgs(append([]int{lineItemID}, unitLineIDs...))
	if _, err := queryColumn[int](tx, "SELECT id FROM receipt_line_items WHERE id IN ("+lineIn+") ORDER BY id FOR UPDATE", lineArgs...); err != nil {
		return false, err
	}
	var line int
	err = tx.QueryRow(`SELECT id FROM receipt_line_items WHERE id = ? AND receipt_id = ? AND price_cents > 0 AND confidence <> 'rejected'`,
		lineItemID, receiptID).Scan(&line)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	if !tripID.Valid {
		// A receipt saved before trips proves only its scanner's own swaps.
		return ownerID == scanner, nil
	}
	// The acceptance must be in a trip, as ownerID's. The scanner's own is
	// always theirs to prove, whatever household they are in now; a
	// housemate's needs the trip's household to be the receipt's and both
	// users' today.
	var tripHH int
	var rebateUser string
	err = tx.QueryRow(`SELECT COALESCE(t.household_id, 0), ts.rebate_user_id FROM trip_swaps ts JOIN trips t ON t.id = ts.trip_id
		WHERE ts.swap_event_id = ?`, swapEventID).Scan(&tripHH, &rebateUser)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if rebateUser != ownerID {
		return false, nil
	}
	if ownerID == scanner {
		return true, nil
	}
	return tripHH != 0 && receiptHH.Int64 == int64(tripHH) && households[scanner] == tripHH && households[ownerID] == tripHH, nil
}

// claimReceiptSQL is true when the verified claim aliased pc may use the
// receipt aliased r as its proof: the claim owner scanned it, or the
// acceptance is on the receipt's trip (a housemate scanned it). The ledger's
// expiry protection uses it, so a household receipt protects the hold too.
//
// A line-proof claim was validated when it was written (lockClaimParties
// under lock), so its receipt counts whoever scanned it.
func claimReceiptSQL(pc, r string) string {
	return fmt.Sprintf(`(%[2]s.user_id = %[1]s.user_id OR %[1]s.line_proof = 1)`, pc, r)
}

// lineSpentSQL is true for the receipt line aliased li while it backs a
// verified claim, as that claim's line or as a further unit of it.
func lineSpentSQL(li string) string {
	return `(EXISTS (SELECT 1 FROM swap_claims lsc WHERE lsc.line_item_id = ` + li + `.id AND lsc.status = 'verified')
		OR EXISTS (SELECT 1 FROM swap_claims luc WHERE luc.id = ` + li + `.unit_of_claim_id AND luc.status = 'verified'))`
}

// reviewWaitingSQL is true for the receipt line aliased rl while it waits for
// the shopper's answer in the check-item review: flagged for an acceptance,
// and neither confirmed nor rejected yet.
func reviewWaitingSQL(rl string) string {
	return rl + ".review_swap_event_id IS NOT NULL AND " + rl + ".confidence <> 'rejected' AND " + rl + ".shopper_confirmed = 0"
}

// reviewLineProtectsSQL is true while acceptance ev has a line waiting in
// the shopper's check-item review on a receipt that arrived before deadline,
// for at most a day past the deadline (Gemini re-check item 6): a shopper
// answering the review late but within that day still gets the hold.
func reviewLineProtectsSQL(ev, deadline string) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM receipt_line_items rl JOIN receipts rr ON rr.id = rl.receipt_id
		WHERE rl.review_swap_event_id = %[1]s AND rl.confidence <> 'rejected'
		  AND `+receiptArrivalSQL("rr")+` < %[2]s AND NOW() < %[2]s + INTERVAL '24 hours')`, ev, deadline)
}

// uploadCoversAcceptanceSQL is true when the pending upload aliased pu may be
// the receipt for the acceptance aliased pe: the owner is uploading it, or a
// current member of the household of a trip holding the acceptance is.
func uploadCoversAcceptanceSQL(pu, pe string) string {
	return fmt.Sprintf(`(%[1]s.user_id = %[2]s.user_id OR EXISTS (SELECT 1 FROM trip_swaps uts JOIN trips ut ON ut.id = uts.trip_id
		WHERE uts.swap_event_id = %[2]s.id AND ut.household_id IS NOT NULL
		  AND ut.household_id = (SELECT household_id FROM users WHERE id = %[1]s.user_id)
		  AND ut.household_id = (SELECT household_id FROM users WHERE id = %[2]s.user_id)))`, pu, pe)
}

// defaultReceiptGraceDays is the window a deal with no grace days set gets,
// for the ledger's hold and for a trip's deadline alike (re-review item 6).
const defaultReceiptGraceDays = 7

// receiptGraceWindow is a deal's receipt window.
func receiptGraceWindow(days int) time.Duration {
	if days <= 0 {
		days = defaultReceiptGraceDays
	}
	return time.Duration(days) * 24 * time.Hour
}

// receiptGraceDaysSQL is receiptGraceWindow in SQL, in days, for column col.
func receiptGraceDaysSQL(col string) string {
	return fmt.Sprintf("(CASE WHEN %[1]s > 0 THEN %[1]s ELSE %[2]d END)", col, defaultReceiptGraceDays)
}

// errReceiptImage is a receipt image that is not canonical base64.
var errReceiptImage = errors.New("receipt image is not valid base64")

// receiptImageHashes decodes each receipt image (raw base64 or a data URL)
// and returns the SHA-256 of each distinct image's bytes, in first-seen
// order, with the images themselves deduplicated the same way. An image
// that is not canonical base64 is refused (Gemini re-check item 1): loose
// encodings of one photo must never hash apart.
func receiptImageHashes(images []string) (hashes, unique []string, err error) {
	seen := map[string]bool{}
	for _, img := range images {
		b64 := strings.TrimSpace(img)
		if strings.HasPrefix(b64, "data:") {
			i := strings.Index(b64, ";base64,")
			if i < 0 {
				return nil, nil, errReceiptImage
			}
			b64 = b64[i+len(";base64,"):]
		}
		raw, derr := base64.StdEncoding.Strict().DecodeString(b64)
		if derr != nil || len(raw) == 0 {
			return nil, nil, errReceiptImage
		}
		sum := sha256.Sum256(raw)
		h := hex.EncodeToString(sum[:])
		if seen[h] {
			continue
		}
		seen[h] = true
		hashes = append(hashes, h)
		unique = append(unique, img)
	}
	if len(hashes) == 0 {
		return nil, nil, errReceiptImage
	}
	return hashes, unique, nil
}

// receiptSetHash names a receipt by its distinct images, order-free.
func receiptSetHash(hashes []string) string {
	sorted := append([]string(nil), hashes...)
	sort.Strings(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, ",")))
	return hex.EncodeToString(sum[:])
}

// receiptImageOwnerKeys are the keys each image of userID's receipt is
// claimed under: the user, and the household they are in now.
func receiptImageOwnerKeys(userID string, householdID int64) []string {
	keys := []string{"u:" + userID}
	if householdID > 0 {
		keys = append(keys, fmt.Sprintf("h:%d", householdID))
	}
	return keys
}

// claimReceiptImages claims every image under every key for receiptID,
// inside tx. It returns false when any image was already claimed: the
// caller rolls back and answers with the stored receipt. The claims are made
// in one sorted order, so two uploads that share images wait for each other
// instead of deadlocking (ChatGPT re-check item 7).
func claimReceiptImages(tx dbExecer, receiptID int, keys, hashes []string) (bool, error) {
	pairs := make([][2]string, 0, len(keys)*len(hashes))
	for _, k := range keys {
		for _, h := range hashes {
			pairs = append(pairs, [2]string{k, h})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i][0] != pairs[j][0] {
			return pairs[i][0] < pairs[j][0]
		}
		return pairs[i][1] < pairs[j][1]
	})
	for _, p := range pairs {
		res, err := tx.Exec("INSERT INTO receipt_images (owner_key, image_hash, receipt_id) VALUES (?, ?, ?) ON CONFLICT DO NOTHING", p[0], p[1], receiptID)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return false, err
		}
	}
	return true, nil
}

// storedReceiptForImages returns a receipt that already holds any of the
// images under any of the keys, or 0.
func storedReceiptForImages(db dbExecer, keys, hashes []string) int {
	if len(keys) == 0 || len(hashes) == 0 {
		return 0
	}
	kIn, kArgs := inArgs(keys)
	hIn, hArgs := inArgs(hashes)
	var id int
	db.QueryRow("SELECT receipt_id FROM receipt_images WHERE owner_key IN ("+kIn+") AND image_hash IN ("+hIn+") ORDER BY receipt_id LIMIT 1",
		append(kArgs, hArgs...)...).Scan(&id)
	return id
}

// recordAddedItem stores, on the accepted swap event, the list item the
// accept inserted (trial, fully_free), so clearing that item snapshots the
// acceptance (Gemini re-check item 2).
func recordAddedItem(tx dbExecer, inserted sql.Result, swapEventID int64) error {
	itemID, err := inserted.LastInsertId()
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE swap_events SET added_item_id = ? WHERE id = ?", itemID, swapEventID)
	return err
}

// --- Photo captures (row 31) --------------------------------------------------

// claimPhotoCapture records that userID sent this photo (and text) now. It
// returns false when the same capture was already taken in the last day, so a
// replay adds nothing. A capture older than a day is claimed again, so the
// same picture sent next week still works.
func claimPhotoCapture(db dbExecer, userID, captureHash string) (bool, error) {
	res, err := db.Exec(`INSERT INTO photo_captures (user_id, capture_hash) VALUES (?, ?)
		ON CONFLICT (user_id, capture_hash) DO UPDATE SET created_at = NOW()
		WHERE photo_captures.created_at < NOW() - INTERVAL '24 hours'`, userID, captureHash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// photoCaptureHash names a photo capture: SHA-256 over the text and every
// image, each length-prefixed so no two inputs share a hash.
func photoCaptureHash(text string, images []string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s", len(text), text)
	for _, img := range images {
		fmt.Fprintf(h, "%d:%s", len(img), img)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func releasePhotoCapture(db dbExecer, userID, captureHash string) {
	if _, err := db.Exec("DELETE FROM photo_captures WHERE user_id = ? AND capture_hash = ?", userID, captureHash); err != nil {
		log.Printf("[parse] releasing photo capture for user %s failed: %v", userID, err)
	}
}
