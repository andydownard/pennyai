package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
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
	Brand, Product  string
	Size            string
	StoreName       string // the trip's store; "" when unknown
	AcceptedAt      time.Time
	Deadline        time.Time
}

// lineCandidate is one receipt line.
type lineCandidate struct {
	ID               int
	PriceCents       int
	RawText          string
	MatchedName      string
	ShopperConfirmed bool
	ReviewEventID    int
}

// receiptFacts are the receipt header fields the server extracted.
type receiptFacts struct {
	StoreName       string
	TransactionDate string // YYYY-MM-DD, "" when unknown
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

// Product evidence on a printed line.
const (
	productAbsent  = iota // some product word is not on the line: a different product
	productAbbrev         // every product word is on the line, some abbreviated
	productPrinted        // the product name is printed in full
)

func productEvidence(raw, product string) int {
	cp := condense(product)
	if cp == "" {
		return productAbsent
	}
	if strings.Contains(condense(raw), cp) {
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
var packSizeRe = regexp.MustCompile(`(?i)(?:^|[^0-9.])(\d+(?:\.\d+)?)\s*(fl\.?\s*oz|oz|lbs?|ct|count|pk|pack|kg|g|ml|l|gal|qt|pt)\b`)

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
// nothing overrides it: an unpriced line, neither brand nor product on the
// line, another pack size, another store, a date outside the window.
// Uncertain evidence is matchReview: brand only (product not printed), brand
// not printed, product abbreviated, pack size not printed, store or date
// unreadable. The shopper's explicit yes in the check-item review verifies an
// uncertain line, never a contradiction.
func matchSwapLine(sw swapCandidate, ln lineCandidate, rc receiptFacts) (matchVerdict, int) {
	if ln.PriceCents <= 0 {
		return matchNone, 0
	}
	// The server's own match (a list name or an abbreviation-database entry,
	// never a review label) counts as evidence once the shopper confirmed it:
	// "HLMNS MYO" confirmed as "Hellmanns Light Mayo" is that product. Until
	// then such a line is only in the check-item review.
	confirmedName := ""
	if ln.ShopperConfirmed && ln.ReviewEventID == 0 {
		confirmedName = ln.MatchedName
	}
	pe := productEvidence(ln.RawText, sw.Product)
	if pe == productAbsent && confirmedName != "" && productEvidence(confirmedName, sw.Product) == productPrinted {
		pe = productAbbrev
	}
	brand := condense(sw.Brand)
	brandOK := brand != "" && strings.Contains(condense(ln.RawText), brand)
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
	if ln.ShopperConfirmed && (ln.ReviewEventID == sw.EventID || ln.ReviewEventID == 0) {
		return matchProven, score
	}
	return matchReview, 0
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

	// trips.store_name stays '' until the app records where the shopper
	// shops (nothing does yet); matchSwapLine skips the store check then.
	var tripID int
	if err := tx.QueryRow("INSERT INTO trips (user_id, household_id) VALUES (?, NULLIF(?, 0)) RETURNING id",
		userID, hh).Scan(&tripID); err != nil {
		return 0, err
	}
	args := append(append([]interface{}{tripID}, memberArgs...), itemArgs...)
	res, err := tx.Exec(`INSERT INTO trip_swaps (trip_id, swap_event_id, deal_id, rebate_user_id, offer_brand, offer_product, offer_size, accepted_at, deadline)
		SELECT ?, se.id, se.deal_id, se.user_id, bd.offer_brand, bd.offer_product, bd.offer_size, se.created_at,
		       se.created_at + make_interval(days => `+receiptGraceDaysSQL("bd.receipt_grace_days")+`)
		FROM swap_events se JOIN brand_deals bd ON bd.id = se.deal_id
		WHERE se.user_id IN (`+memberIn+`) AND se.item_id IN (`+itemIn+`) AND se.action = 'accepted'
		  AND se.created_at + make_interval(days => `+receiptGraceDaysSQL("bd.receipt_grace_days")+`) >= NOW()
		  AND NOT EXISTS (SELECT 1 FROM swap_claims sc WHERE sc.swap_event_id = se.id AND sc.status = 'verified')
		ON CONFLICT (swap_event_id) DO NOTHING`, args...)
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
			userID, userID).Scan(&tripID)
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
const visibleTripSQL = `((household_id IS NOT NULL AND household_id = (SELECT household_id FROM users WHERE id = ?))
	OR (household_id IS NULL AND user_id = ?))`

// clearListSavingTrip deletes the household's whole list and, in the same
// transaction, saves the trip for the accepted swaps on the deleted items.
func (s *Server) clearListSavingTrip(userID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	whereClause, whereArgs := householdItemsWhereClause(tx, userID)
	rows, err := tx.Query("DELETE FROM list_items WHERE "+whereClause+" RETURNING id", whereArgs...)
	if err != nil {
		return err
	}
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := snapshotTripTx(tx, userID, ids); err != nil {
		return err
	}
	return tx.Commit()
}

// tripVisibleTo reports whether userID may use tripID now.
func tripVisibleTo(db dbExecer, tripID int, userID string) bool {
	var ok int
	err := db.QueryRow(`SELECT 1 FROM trips WHERE id = ? AND `+visibleTripSQL, tripID, userID, userID).Scan(&ok)
	return err == nil
}

// claimableSwaps returns the acceptances receiptID can prove for scannerID:
// its trip's unproven acceptances whose rebate owner is the scanner or still
// in the trip's household. Only a receipt saved before trips existed has no
// trip; it may prove the scanner's own unproven acceptances.
func claimableSwaps(db dbExecer, receiptID int, scannerID string) ([]swapCandidate, error) {
	var tripID int
	if err := db.QueryRow("SELECT COALESCE(trip_id, 0) FROM receipts WHERE id = ? AND user_id = ?", receiptID, scannerID).Scan(&tripID); err != nil {
		return nil, err
	}
	var rows *sql.Rows
	var err error
	if tripID > 0 {
		if !tripVisibleTo(db, tripID, scannerID) {
			return nil, nil
		}
		rows, err = db.Query(`SELECT ts.swap_event_id, ts.deal_id, ts.rebate_user_id, ts.offer_brand, ts.offer_product, ts.offer_size,
				t.store_name, to_char(ts.accepted_at AT TIME ZONE 'UTC', 'YYYY-MM-DD'), to_char(ts.deadline AT TIME ZONE 'UTC', 'YYYY-MM-DD')
			FROM trip_swaps ts JOIN trips t ON t.id = ts.trip_id
			WHERE ts.trip_id = ?
			  AND (ts.rebate_user_id = ? OR (t.household_id IS NOT NULL
			       AND t.household_id = (SELECT household_id FROM users u WHERE u.id = ts.rebate_user_id)))
			  AND NOT EXISTS (SELECT 1 FROM swap_claims sc WHERE sc.swap_event_id = ts.swap_event_id AND sc.status = 'verified')
			ORDER BY ts.swap_event_id`, tripID, scannerID)
	} else {
		rows, err = db.Query(`SELECT se.id, se.deal_id, se.user_id, bd.offer_brand, bd.offer_product, bd.offer_size, '',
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
		if err := rows.Scan(&c.EventID, &c.DealID, &c.OwnerID, &c.Brand, &c.Product, &c.Size, &c.StoreName, &accepted, &deadline); err != nil {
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

// assignLines pairs acceptances with distinct proven lines, most specific
// product first, and lists the lines to send to review for acceptances left
// unproven (one line each, never a line already used or flagged).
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
		usedSwap[p.si], usedLine[p.li] = true, true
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
	ClaimID     int
	SwapEventID int
	DealID      int
	ReceiptID   int
	LineItemID  int
	UserID      string // who gets the rebate
	PriceCents  int
	RawText     string // the printed line, for a settlement-time recheck
	Confirmed   bool   // the shopper said yes to this line in review
}

// stillNames reports whether the proven line still names the offer: the
// brand or the product is printed on it, or the shopper confirmed it.
// Settlement rechecks this before any money moves.
func (p ProvenLine) stillNames(offerBrand, offerProduct string) bool {
	if p.Confirmed {
		return true
	}
	b := condense(offerBrand)
	return (b != "" && strings.Contains(condense(p.RawText), b)) || productEvidence(p.RawText, offerProduct) != productAbsent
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
		       rli.raw_text, rli.shopper_confirmed = 1
		FROM swap_claims sc JOIN receipt_line_items rli ON rli.id = sc.line_item_id AND rli.receipt_id = sc.receipt_id
		WHERE sc.swap_event_id = ? AND sc.status = 'verified' AND sc.line_proof = 1
		  AND rli.price_cents > 0 AND rli.confidence <> 'rejected'`, swapEventID).
		Scan(&p.ClaimID, &p.SwapEventID, &p.DealID, &p.ReceiptID, &p.LineItemID, &p.UserID, &p.PriceCents, &p.RawText, &p.Confirmed)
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
// re-review item 4): their own acceptance, or one on the receipt's trip in a
// household both are still in. It also locks the line and rechecks it is
// priced and not rejected (item 3). false means write no claim.
func lockClaimParties(tx dbExecer, receiptID, swapEventID int, ownerID string, lineItemID int) (bool, error) {
	var scanner string
	var tripID int
	if err := tx.QueryRow("SELECT user_id, COALESCE(trip_id, 0) FROM receipts WHERE id = ?", receiptID).Scan(&scanner, &tripID); err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, err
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

	if tripID == 0 {
		// A receipt saved before trips proves only its scanner's own swaps.
		return ownerID == scanner, nil
	}
	var tripHH int
	err = tx.QueryRow(`SELECT COALESCE(t.household_id, 0) FROM trips t JOIN trip_swaps ts ON ts.trip_id = t.id
		WHERE t.id = ? AND ts.swap_event_id = ?`, tripID, swapEventID).Scan(&tripHH)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if ownerID == scanner {
		return tripHH == 0 || households[scanner] == tripHH, nil
	}
	return tripHH != 0 && households[scanner] == tripHH && households[ownerID] == tripHH, nil
}

// claimReceiptSQL is true when the verified claim aliased pc may use the
// receipt aliased r as its proof: the claim owner scanned it, or the
// acceptance is on the receipt's trip (a housemate scanned it). The ledger's
// expiry protection uses it, so a household receipt protects the hold too.
func claimReceiptSQL(pc, r string) string {
	return fmt.Sprintf(`(%[2]s.user_id = %[1]s.user_id OR EXISTS (SELECT 1 FROM trip_swaps cts
		WHERE cts.trip_id = %[2]s.trip_id AND cts.swap_event_id = %[1]s.swap_event_id))`, pc, r)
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

// receiptImageHash names a receipt photo set by its decoded image bytes, so
// a data URL and raw base64 of the same JPEG hash alike (re-review item 1).
// An image that is not valid base64 is hashed as sent.
func receiptImageHash(images []string) string {
	h := sha256.New()
	for _, img := range images {
		b64 := strings.TrimSpace(img)
		if strings.HasPrefix(b64, "data:") {
			if i := strings.Index(b64, ","); i >= 0 {
				b64 = b64[i+1:]
			}
		}
		b64 = strings.Map(func(r rune) rune {
			if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
				return -1
			}
			return r
		}, b64)
		raw, err := base64.StdEncoding.Strict().DecodeString(b64)
		if err != nil {
			raw, err = base64.RawStdEncoding.Strict().DecodeString(strings.TrimRight(b64, "="))
		}
		if err != nil {
			raw = []byte(img)
		}
		fmt.Fprintf(h, "%d:", len(raw))
		h.Write(raw)
	}
	return hex.EncodeToString(h.Sum(nil))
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
