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

// The deploy's one-time steps, by their data_migrations names: setting aside
// claims written before the verified-line matcher, and reading their
// receipts again.
const (
	supersedeLegacyClaimsMigration = "pr160_supersede_unsettled_legacy_claims"
	reproveSupersededMigration     = "pr160_reprove_superseded_claims"
)

// initReceiptTripSchema adds the trip tables and columns. Additive only.
func initReceiptTripSchema(db dbExecer) error {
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

	// One-time data migrations, each run at most once (Fable item 6).
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS data_migrations (
			name   TEXT PRIMARY KEY,
			ran_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`); err != nil {
		return fmt.Errorf("creating data_migrations table: %w", err)
	}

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
	// (recordVerifiedClaim). Only those price a rebate (ProvenLine); a claim
	// written before has 0 and never moves money on its own (release review
	// item 1 of PR 160). Settlement and its retries are the ledger's
	// (onSwapPurchaseProven, retryProvenSettlements).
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

	// Fable re-check item 6 and ChatGPT re-check item 1, once: a claim
	// written before the verified-line matcher (line_proof = 0) whose rebate
	// has not reached the shopper is set aside as 'superseded', so no
	// shopper is paid on old proof and the new matcher can prove the
	// acceptance again from its receipt (reproveSupersededClaims). What the
	// brand already paid on it stays paid; the shopper's payout waits for a
	// proving line (payableRebateSQL). A claim whose rebate was paid,
	// issued, ended or is in a payout is left as it is. Its receipt stops
	// counting it. The marker insert, the update and the recount are one
	// statement, so it runs exactly once.
	if _, err := db.Exec(`WITH m AS (
			INSERT INTO data_migrations (name) VALUES ('` + supersedeLegacyClaimsMigration + `')
			ON CONFLICT DO NOTHING RETURNING name),
		set_aside AS (
			UPDATE swap_claims sc SET status = 'superseded'
			WHERE EXISTS (SELECT 1 FROM m)
			  AND sc.status = 'verified' AND sc.line_proof = 0
			  AND NOT EXISTS (SELECT 1 FROM swap_rebates sr WHERE sr.swap_event_id = sc.swap_event_id
			                  AND (sr.status IN ('issued', 'paid', 'ended') OR sr.payout_id IS NOT NULL))
			RETURNING sc.id, sc.receipt_id)
		UPDATE receipts r SET swaps_verified = (SELECT COUNT(*) FROM swap_claims c
			WHERE c.receipt_id = r.id AND c.status = 'verified' AND c.id NOT IN (SELECT id FROM set_aside))
		WHERE r.id IN (SELECT receipt_id FROM set_aside)`); err != nil {
		log.Printf("[schema] WARNING superseding legacy claims failed: %v", err)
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
	Units           int    // units the receipt must show: a BOGO's two (dealProofUnitsSQL)
	Competitor      string // the product the deal swaps away from
	StoreName       string // the trip's store; "" when unknown
	AcceptedAt      time.Time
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
	TransactionDate string   // YYYY-MM-DD, "" when unknown
	TotalCents      int      // 0 when unknown
	KnownBrands     []string // brand names the app knows (brands table)
}

// purchaseIdentified reports whether a receipt names its purchase: a
// transaction date and a total. Without them one purchase photographed twice
// cannot be told from two, so the receipt proves nothing (ChatGPT re-check
// item 2: withhold rather than pay).
func purchaseIdentified(transactionDate string, totalCents int) bool {
	return strings.TrimSpace(transactionDate) != "" && totalCents > 0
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
// abbreviated, pack size not printed, store unreadable, a date printed but
// unreadable. The shopper's explicit yes in the check-item review verifies an
// uncertain line, never a contradiction.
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

	// Date: from the day before acceptance (time zones) to the day after the
	// deadline.
	if d, err := time.Parse("2006-01-02", strings.TrimSpace(rc.TransactionDate)); err != nil {
		uncertain = true
	} else {
		from := truncDay(sw.AcceptedAt).AddDate(0, 0, -1)
		to := truncDay(sw.Deadline).AddDate(0, 0, 1)
		if d.Before(from) || d.After(to) {
			return matchNone, 0
		}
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
// known brand other than the offer's. A brand inside the offer's own brand or
// product ("Oat" in "Oatly Oat Milk") never counts against it. The competitor
// the deal names counts at any length ("Jif", ChatGPT re-check item 4); a
// known brand or the competitor's first word shorter than four letters is
// ignored ("All").
func lineNamesOtherBrand(raw string, sw swapCandidate, known []string) bool {
	text := condense(raw)
	lineWords := map[string]bool{}
	for _, w := range words(raw) {
		lineWords[w] = true
	}
	offer := condense(sw.Brand + " " + sw.Product)
	ob := condense(sw.Brand)
	names := func(name string, minLetters int) bool {
		c := condense(name)
		if c == "" || len(c) < minLetters || strings.Contains(offer, c) || (ob != "" && strings.Contains(c, ob)) {
			return false
		}
		ws := words(name)
		if len(ws) == 1 {
			return lineWords[ws[0]]
		}
		return strings.Contains(text, c)
	}
	if comp := strings.TrimSpace(sw.Competitor); comp != "" {
		if names(comp, 1) {
			return true
		}
		// The competitor's brand word alone ("SKIPPY CRMY PB").
		if ws := words(comp); len(ws) > 1 && names(ws[0], 4) {
			return true
		}
	}
	for _, b := range known {
		if names(b, 4) {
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

func inArgs(values []string) (string, []interface{}) {
	args := make([]interface{}, len(values))
	for i, v := range values {
		args[i] = v
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(values)), ","), args
}

// openAcceptanceSQL is true for accepted swap se of deal bd that is inside
// its receipt window and not proven yet.
var openAcceptanceSQL = `se.action = 'accepted'
	AND se.created_at + make_interval(days => ` + receiptGraceDaysSQL("bd.receipt_grace_days") + `) >= NOW()
	AND NOT EXISTS (SELECT 1 FROM swap_claims sc WHERE sc.swap_event_id = se.id AND sc.status = 'verified')`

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

// insertTripSwapsSQL saves into trip ? (its first placeholder) the open
// acceptances matching where (conditions on se and bd, whose placeholders
// follow), with the terms a receipt must match and the deadline. An
// acceptance already in a trip stays in that one.
func insertTripSwapsSQL(where string) string {
	return `INSERT INTO trip_swaps (trip_id, swap_event_id, deal_id, rebate_user_id, offer_brand, offer_product, offer_size, accepted_at, deadline,
			competitor_product, required_quantity)
		SELECT ?, se.id, se.deal_id, se.user_id, bd.offer_brand, ` + dealProofProductSQL("bd") + `, ` + dealProofSizeSQL("bd") + `, se.created_at,
		       se.created_at + make_interval(days => ` + receiptGraceDaysSQL("bd.receipt_grace_days") + `), COALESCE(bd.competitor_product, ''),
		       ` + dealProofUnitsSQL("bd") + `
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
func snapshotTripTx(tx dbExecer, userID string, itemIDs []int) (int, error) {
	if len(itemIDs) == 0 {
		return 0, nil
	}
	hh, members := tripHousehold(tx, userID)
	memberIn, memberArgs := inArgs(members)
	itemIn := strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",")
	itemArgs := make([]interface{}, len(itemIDs))
	for i, id := range itemIDs {
		itemArgs[i] = id
	}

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
// outside it.
func currentTripFor(db *PGDB, userID string) (int, error) {
	hh, members := tripHousehold(db, userID)
	memberIn, memberArgs := inArgs(members)

	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var itemIDs []int
	rows, err := tx.Query("SELECT id FROM list_items WHERE user_id IN ("+memberIn+")", memberArgs...)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		itemIDs = append(itemIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	tripID, err := snapshotTripTx(tx, userID, itemIDs)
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
	whereClause, whereArgs := householdItemsWhereClause(s.db, userID)
	_, err := s.deleteListItemsSavingTrip(userID, "DELETE FROM list_items WHERE "+whereClause, whereArgs...)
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

// samePurchaseClaimedSQL is true when line lineExpr of receipt receiptExpr,
// offered as proof of acceptance eventExpr, is a purchase the household
// already claimed (Fable re-check item 1): another receipt with the same
// purchase date and total holds a verified claim on a line with the same
// printed text (letters and digits) and price, and the two claims share a
// scanner or a household. A claim's households are its receipt's (where it
// was sent) and its acceptance's trip's (where the shopping was), so a
// housemate who leaves, before or after the household claims, cannot claim
// the household's purchase again (ChatGPT re-check item 2). A receipt saved
// with no household might be anyone's, so it shares one with every claim, and
// a claimed receipt whose total is gone (a purged account's, or one read
// before totals mattered) is matched on its date alone: either way withheld
// rather than paid. A retaken photo has new bytes, so image dedupe misses
// it; this catches it. A receipt without its date or total proves nothing at
// all (purchaseIdentified). Two households may each claim one paper receipt
// (Andy decides). Placeholders, in order: receipt, line, acceptance. Run it
// after lockPurchaseClaims.
func samePurchaseClaimedSQL(receiptExpr, lineExpr, eventExpr string) string {
	theirs := tripHouseholdSQL("oc.swap_event_id")
	return `EXISTS (SELECT 1 FROM receipts nr JOIN receipt_line_items nl ON nl.receipt_id = nr.id
		JOIN receipts orr ON orr.id <> nr.id AND orr.transaction_date = nr.transaction_date
		  AND (orr.total_cents = nr.total_cents OR orr.total_cents = 0)
		JOIN swap_claims oc ON oc.receipt_id = orr.id AND oc.status = 'verified'
		JOIN receipt_line_items ol ON ol.id = oc.line_item_id AND ol.price_cents = nl.price_cents
		  AND ` + condenseSQL("ol.raw_text") + ` = ` + condenseSQL("nl.raw_text") + `
		WHERE nr.id = ` + receiptExpr + ` AND nl.id = ` + lineExpr + `
		  AND (orr.user_id = nr.user_id OR orr.household_id IS NULL OR nr.household_id IS NULL
		       OR nr.household_id IN (orr.household_id, ` + theirs + `)
		       OR ` + tripHouseholdSQL(eventExpr) + ` IN (orr.household_id, ` + theirs + `)))`
}

// lockPurchaseClaims makes, inside tx, claims on one purchase (the receipt's
// date and total, the line's printed text and price) take turns, so two
// photos of one receipt proven at the same moment cannot both find no claim
// (samePurchaseClaimedSQL). Take it before any other lock of the claim.
func lockPurchaseClaims(tx dbExecer, receiptID, lineItemID int) error {
	_, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('purchase:' || r.transaction_date || ':' || r.total_cents || ':' || li.price_cents || ':' || `+condenseSQL("li.raw_text")+`))
		FROM receipts r JOIN receipt_line_items li ON li.receipt_id = r.id WHERE r.id = ? AND li.id = ?`, receiptID, lineItemID)
	return err
}

// deleteListItemsSavingTrip runs deleteSQL (a DELETE FROM list_items ...
// with its args) and, in the same transaction, saves the trip for the
// accepted swaps on the deleted items, so a swipe delete or Penny's "remove"
// never strands a rebate (Fable re-check item 5). Returns the rows deleted.
func (s *Server) deleteListItemsSavingTrip(userID, deleteSQL string, args ...interface{}) (int, error) {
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
	rows, err := tx.Query(deleteSQL+" RETURNING id", args...)
	if err != nil {
		return 0, err
	}
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if _, err := snapshotTripTx(tx, userID, ids); err != nil {
		return 0, err
	}
	return len(ids), tx.Commit()
}

// backfillOrphanAcceptances puts into a trip every open acceptance that is
// in none and whose list items are gone (cleared before trips existed, the
// deploy boundary), one trip per rebate owner. Idempotent: an acceptance in
// a trip is never touched again.
func (s *Server) backfillOrphanAcceptances() {
	users, err := queryColumn[string](s.db, `SELECT DISTINCT se.user_id FROM swap_events se JOIN brand_deals bd ON bd.id = se.deal_id
		WHERE `+openAcceptanceSQL+` AND `+orphanAcceptanceSQL)
	if err != nil {
		log.Printf("[trips] orphan acceptance lookup failed: %v", err)
		return
	}
	for _, u := range users {
		if err := s.backfillOrphansFor(u); err != nil {
			log.Printf("[trips] orphan backfill for %s failed: %v", u, err)
		}
	}
}

func (s *Server) backfillOrphansFor(userID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var tripID int
	if err := tx.QueryRow("INSERT INTO trips (user_id, household_id) VALUES (?, (SELECT household_id FROM users WHERE id = ?)) RETURNING id",
		userID, userID).Scan(&tripID); err != nil {
		return err
	}
	res, err := tx.Exec(insertTripSwapsSQL("se.user_id = ? AND "+orphanAcceptanceSQL), tripID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil // nothing left: the deferred rollback drops the empty trip
	}
	return tx.Commit()
}

// reproveSupersededClaims reads again, once, every receipt holding a claim
// the one-time migration set aside, with the verified-line matcher: a
// receipt sent before the deploy proves its acceptance from its own line, or
// puts the line in the shopper's check-item review, without a new photo
// (the same photo would be answered as already read). Nothing pays without
// a line that proves it.
//
// One instance reads at a time (ChatGPT re-check item 6): the work runs
// under an advisory lock held by its own transaction, and an instance that
// finds the lock taken leaves the work to the one holding it. The done
// marker is written in that transaction only when every receipt was read
// without an error; otherwise the next boot reads them again (an acceptance
// already proven is not read twice). Until the marker exists, a set-aside
// claim keeps its hold (supersededClaimProtectsSQL).
func (s *Server) reproveSupersededClaims() {
	lock, err := s.db.Begin()
	if err != nil {
		log.Printf("[trips] %s: %v", reproveSupersededMigration, err)
		return
	}
	defer lock.Rollback()
	var mine bool
	if err := lock.QueryRow("SELECT pg_try_advisory_xact_lock(hashtext(?))", reproveSupersededMigration).Scan(&mine); err != nil || !mine {
		return
	}
	// Only after the set-aside ran (a boot whose set-aside failed tries it
	// again at the next boot, and the recheck waits for it), and only once.
	var setAside, done bool
	if err := lock.QueryRow(`SELECT EXISTS (SELECT 1 FROM data_migrations WHERE name = ?), EXISTS (SELECT 1 FROM data_migrations WHERE name = ?)`,
		supersedeLegacyClaimsMigration, reproveSupersededMigration).Scan(&setAside, &done); err != nil || !setAside || done {
		return
	}
	rows, err := lock.Query(`SELECT DISTINCT r.id, r.user_id FROM receipts r JOIN swap_claims sc ON sc.receipt_id = r.id
		WHERE sc.status = 'superseded'
		  AND NOT EXISTS (SELECT 1 FROM swap_claims v WHERE v.swap_event_id = sc.swap_event_id AND v.status = 'verified')
		ORDER BY r.id`)
	if err != nil {
		log.Printf("[trips] superseded claim lookup failed: %v", err)
		return
	}
	type read struct {
		id   int
		user string
	}
	var receipts []read
	for rows.Next() {
		var r read
		if err := rows.Scan(&r.id, &r.user); err != nil {
			rows.Close()
			log.Printf("[trips] superseded claim lookup failed: %v", err)
			return
		}
		receipts = append(receipts, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		log.Printf("[trips] superseded claim lookup failed: %v", err)
		return
	}
	failed := 0
	for _, r := range receipts {
		if _, err := s.verifySwapPurchasesErr(r.user, r.id); err != nil {
			failed++
			log.Printf("[trips] reading receipt %d again failed: %v", r.id, err)
		}
	}
	if failed > 0 {
		log.Printf("[trips] %d receipts were not read again; %s runs again at the next boot", failed, reproveSupersededMigration)
		return
	}
	if _, err := lock.Exec("INSERT INTO data_migrations (name) VALUES (?) ON CONFLICT DO NOTHING", reproveSupersededMigration); err != nil {
		log.Printf("[trips] marking %s done failed: %v", reproveSupersededMigration, err)
		return
	}
	if err := lock.Commit(); err != nil {
		log.Printf("[trips] marking %s done failed: %v", reproveSupersededMigration, err)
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
	var rows *sql.Rows
	var err error
	if tripID.Valid {
		rows, err = db.Query(`SELECT ts.swap_event_id, ts.deal_id, ts.rebate_user_id, ts.offer_brand, ts.offer_product, ts.offer_size,
				ts.required_quantity, ts.competitor_product, t.store_name,
				to_char(ts.accepted_at AT TIME ZONE 'UTC', 'YYYY-MM-DD'), to_char(ts.deadline AT TIME ZONE 'UTC', 'YYYY-MM-DD')
			FROM trip_swaps ts JOIN trips t ON t.id = ts.trip_id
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
				to_char(se.created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD'),
				to_char((se.created_at + make_interval(days => `+receiptGraceDaysSQL("bd.receipt_grace_days")+`)) AT TIME ZONE 'UTC', 'YYYY-MM-DD')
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
		if err := rows.Scan(&c.EventID, &c.DealID, &c.OwnerID, &c.Brand, &c.Product, &c.Size, &c.Units, &c.Competitor, &c.StoreName, &accepted, &deadline); err != nil {
			return nil, err
		}
		c.AcceptedAt, _ = time.Parse("2006-01-02", accepted)
		c.Deadline, _ = time.Parse("2006-01-02", deadline)
		out = append(out, c)
	}
	return out, rows.Err()
}

// assignment is one acceptance proven by one line.
type assignment struct {
	swap swapCandidate
	line lineCandidate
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
// not in used that are printed the same (text and price), as a BOGO's second
// box usually is. ok is false when the receipt shows fewer units (ChatGPT
// re-check item 5).
func unitLines(lines []lineCandidate, li, need int, used map[int]bool) (spent []int, ok bool) {
	spent, units := []int{li}, lineUnits(lines[li])
	for lj := range lines {
		if units >= need {
			break
		}
		if lj == li || used[lj] || lines[lj].PriceCents != lines[li].PriceCents || condense(lines[lj].RawText) != condense(lines[li].RawText) {
			continue
		}
		spent = append(spent, lj)
		units += lineUnits(lines[lj])
	}
	return spent, units >= need
}

// withoutSpentUnits drops from lines (receiptID's lines no claim names) the
// units that claims already on the receipt spent beyond their own line
// (unitLines), so reading the receipt again never proves another acceptance
// with a BOGO's second box.
func withoutSpentUnits(db dbExecer, receiptID int, lines []lineCandidate) ([]lineCandidate, error) {
	rows, err := db.Query(`SELECT l.id, l.price_cents, l.quantity, l.raw_text, COALESCE(ts.required_quantity, `+dealProofUnitsSQL("bd")+`)
		FROM swap_claims sc JOIN receipt_line_items l ON l.id = sc.line_item_id
		JOIN brand_deals bd ON bd.id = sc.deal_id
		LEFT JOIN trip_swaps ts ON ts.swap_event_id = sc.swap_event_id
		WHERE sc.receipt_id = ? AND sc.status = 'verified' ORDER BY sc.id`, receiptID)
	if err != nil {
		return nil, err
	}
	type claimed struct {
		line lineCandidate
		need int
	}
	var multi []claimed
	for rows.Next() {
		var c claimed
		if err := rows.Scan(&c.line.ID, &c.line.PriceCents, &c.line.Quantity, &c.line.RawText, &c.need); err != nil {
			rows.Close()
			return nil, err
		}
		if c.need > lineUnits(c.line) {
			multi = append(multi, c)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// all is the claim's line followed by lines; used marks, by index in
	// all, the lines an earlier claim spent.
	all := append([]lineCandidate{{}}, lines...)
	used := map[int]bool{}
	for _, c := range multi {
		all[0] = c.line
		spent, _ := unitLines(all, 0, c.need, used)
		for _, i := range spent[1:] {
			used[i] = true
		}
	}
	var kept []lineCandidate
	for i, l := range lines {
		if !used[i+1] {
			kept = append(kept, l)
		}
	}
	return kept, nil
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
		spent, ok := unitLines(lines, p.li, swaps[p.si].Units, usedLine)
		if !ok {
			continue // fewer units than the deal needs: a BOGO's one box
		}
		usedSwap[p.si] = true
		for _, li := range spent {
			usedLine[li] = true
		}
		proven = append(proven, assignment{swaps[p.si], lines[p.li]})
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
				review = append(review, assignment{sw, ln})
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
// (line_proof = 1), and only while
// its line is positive-priced and not rejected by the shopper. A claim saved
// before that path existed proves nothing here: it stays pending for admin
// review instead of debiting a brand from proof nobody rechecked.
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
// It also locks the line and rechecks it is priced and not rejected (item 3),
// and that the receipt names its purchase (purchaseIdentified). false means
// write no claim.
func lockClaimParties(tx dbExecer, receiptID, swapEventID int, ownerID string, lineItemID int) (bool, error) {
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
	rows, err := tx.Query("SELECT id, COALESCE(household_id, 0) FROM users WHERE id IN ("+in+") ORDER BY id FOR UPDATE", args...)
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

	var line int
	err = tx.QueryRow(`SELECT id FROM receipt_line_items WHERE id = ? AND receipt_id = ? AND price_cents > 0 AND confidence <> 'rejected' FOR UPDATE`,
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

// supersededClaimProtectsSQL is true while acceptance ev has a claim the
// deploy set aside on a receipt that arrived before deadline and the deploy's
// recheck has not finished (ChatGPT re-check item 6): expiry never takes a
// hold the recheck may still prove from that receipt.
func supersededClaimProtectsSQL(ev, deadline string) string {
	return fmt.Sprintf(`(NOT EXISTS (SELECT 1 FROM data_migrations dm WHERE dm.name = '`+reproveSupersededMigration+`')
		AND EXISTS (SELECT 1 FROM swap_claims supc JOIN receipts supr ON supr.id = supc.receipt_id
			WHERE supc.swap_event_id = %[1]s AND supc.status = 'superseded' AND `+receiptArrivalSQL("supr")+` < %[2]s))`, ev, deadline)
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
