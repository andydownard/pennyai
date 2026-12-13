package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log"
	"sort"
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

	// One upload per image per trip, alongside the existing one per user.
	addColumnIfNotExists(db, "receipts", "trip_id", "INTEGER DEFAULT NULL")
	createIndexIfNotExists(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_receipts_trip_hash_uniq
		ON receipts(trip_id, image_hash) WHERE trip_id IS NOT NULL`)

	// A claim is unsettled work until its settlement ran (review item 6).
	addColumnIfNotExists(db, "swap_claims", "settled_at", "TIMESTAMPTZ DEFAULT NULL")
	createIndexIfNotExists(db, `CREATE INDEX IF NOT EXISTS idx_swap_claims_unsettled
		ON swap_claims(id) WHERE status = 'verified' AND settled_at IS NULL`)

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
// Light Mayo, 30 oz" and "HELLMANNS LIGHT MAYO 30OZ" compare equal.
func condense(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sizeMatches reports whether text names the pack size: "64 fl oz" matches
// "64FLOZ" and "64OZ".
func sizeMatches(text, size string) bool {
	cs := condense(size)
	if cs == "" {
		return true
	}
	return strings.Contains(text, cs) || strings.Contains(text, strings.Replace(cs, "fl", "", 1))
}

// matchSwapLine decides whether line proves sw on a receipt with facts rc.
// score ranks proven pairs: the longer the product named, the more specific
// the match, so "Oat Milk Barista" claims its line before "Oat Milk" does.
//
// A clear contradiction (unpriced line, another store, a date outside the
// window) is matchNone. Missing evidence (pack size, brand, store or date not
// on the receipt) is matchReview. A shopper's yes in review settles missing
// evidence for the acceptance the line was flagged for, never a contradiction.
func matchSwapLine(sw swapCandidate, ln lineCandidate, rc receiptFacts) (matchVerdict, int) {
	if ln.PriceCents <= 0 {
		return matchNone, 0
	}
	// Proof is read from the printed line only. matched_name is a guess (a
	// list name, an abbreviation, or the label a review flag wrote), so it
	// counts only once the shopper has confirmed it.
	text := condense(ln.RawText)
	brand, product := condense(sw.Brand), condense(sw.Product)
	brandOK := brand != "" && strings.Contains(text, brand)
	productOK := product != "" && strings.Contains(text, product)
	if !brandOK && !productOK {
		return matchNone, 0
	}

	uncertain := !brandOK || !productOK || !sizeMatches(text, sw.Size)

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

	score := len(product)
	if !uncertain {
		return matchProven, score
	}
	if ln.ShopperConfirmed {
		if ln.ReviewEventID == sw.EventID {
			return matchProven, score
		}
		// The shopper confirmed the server's own match for this line.
		name := condense(ln.MatchedName)
		if ln.ReviewEventID == 0 &&
			(brandOK || (brand != "" && strings.Contains(name, brand))) &&
			(productOK || (product != "" && strings.Contains(name, product))) {
			return matchProven, score
		}
	}
	return matchReview, 0
}

func truncDay(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// --- Trips --------------------------------------------------------------------

// snapshotTrip saves a trip for userID's household with every accepted swap
// that is not yet in a trip, not yet proven and not past its deadline, and
// returns its id. With nothing new to save it returns the household's latest
// trip (0 if none). Run it before a list is cleared.
func snapshotTrip(db *PGDB, userID string) (int, error) {
	hh := getUserHouseholdID(db, userID)
	members, _ := getHouseholdUserIDs(db, userID)
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(members)), ",")
	args := make([]interface{}, 0, len(members))
	for _, m := range members {
		args = append(args, m)
	}

	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var storeName string
	tx.QueryRow(`SELECT COALESCE(s.name, '') FROM shopping_trips st JOIN stores s ON s.id = st.store_id
		WHERE st.user_id = ? AND st.trip_date >= date('now', '-1 day') ORDER BY st.created_at DESC LIMIT 1`, userID).Scan(&storeName)

	var tripID int
	if err := tx.QueryRow("INSERT INTO trips (user_id, household_id, store_name) VALUES (?, NULLIF(?, 0), ?) RETURNING id",
		userID, hh, storeName).Scan(&tripID); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`INSERT INTO trip_swaps (trip_id, swap_event_id, deal_id, rebate_user_id, offer_brand, offer_product, offer_size, accepted_at, deadline)
		SELECT ?, se.id, se.deal_id, se.user_id, bd.offer_brand, bd.offer_product, bd.offer_size, se.created_at,
		       se.created_at + make_interval(days => GREATEST(bd.receipt_grace_days, 1))
		FROM swap_events se JOIN brand_deals bd ON bd.id = se.deal_id
		WHERE se.user_id IN (`+placeholders+`) AND se.action = 'accepted'
		  AND se.created_at + make_interval(days => GREATEST(bd.receipt_grace_days, 1)) >= NOW()
		  AND NOT EXISTS (SELECT 1 FROM swap_claims sc WHERE sc.swap_event_id = se.id AND sc.status = 'verified')
		ON CONFLICT (swap_event_id) DO NOTHING`, append([]interface{}{tripID}, args...)...)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return tripID, tx.Commit()
	}
	tx.Rollback()

	// Nothing new: the latest trip this household (or this user) saved.
	var latest int
	err = db.QueryRow(`SELECT id FROM trips WHERE (user_id = ? OR (household_id IS NOT NULL AND household_id = NULLIF(?, 0)))
		ORDER BY id DESC LIMIT 1`, userID, hh).Scan(&latest)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return latest, err
}

// tripVisibleTo reports whether userID saved tripID or is in its household now.
func tripVisibleTo(db dbExecer, tripID int, userID string) bool {
	var ok int
	err := db.QueryRow(`SELECT 1 FROM trips t WHERE t.id = ? AND (t.user_id = ?
		OR (t.household_id IS NOT NULL AND t.household_id = (SELECT household_id FROM users WHERE id = ?)))`,
		tripID, userID, userID).Scan(&ok)
	return err == nil
}

// claimableSwaps returns the acceptances receiptID can prove for scannerID:
// its trip's unproven acceptances, or for a receipt saved before trips
// existed, the scanner's own unproven acceptances.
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
			  AND NOT EXISTS (SELECT 1 FROM swap_claims sc WHERE sc.swap_event_id = ts.swap_event_id AND sc.status = 'verified')
			ORDER BY ts.swap_event_id`, tripID)
	} else {
		rows, err = db.Query(`SELECT se.id, se.deal_id, se.user_id, bd.offer_brand, bd.offer_product, bd.offer_size, '',
				to_char(se.created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD'),
				to_char((se.created_at + make_interval(days => GREATEST(bd.receipt_grace_days, 1))) AT TIME ZONE 'UTC', 'YYYY-MM-DD')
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
}

// provenLineForAcceptance returns the proven line for swapEventID, or false
// when the acceptance has no verified claim with a positive-priced line.
func provenLineForAcceptance(db dbExecer, swapEventID int) (ProvenLine, bool, error) {
	var p ProvenLine
	err := db.QueryRow(`SELECT sc.id, sc.swap_event_id, sc.deal_id, sc.receipt_id, rli.id, sc.user_id, rli.price_cents
		FROM swap_claims sc JOIN receipt_line_items rli ON rli.id = sc.line_item_id AND rli.receipt_id = sc.receipt_id
		WHERE sc.swap_event_id = ? AND sc.status = 'verified' AND rli.price_cents > 0`, swapEventID).
		Scan(&p.ClaimID, &p.SwapEventID, &p.DealID, &p.ReceiptID, &p.LineItemID, &p.UserID, &p.PriceCents)
	if err == sql.ErrNoRows {
		return ProvenLine{}, false, nil
	}
	if err != nil {
		return ProvenLine{}, false, err
	}
	return p, true, nil
}

// --- Settlement retry (review item 6) ----------------------------------------

// settleUnsettledClaims runs settlement for every verified claim whose
// settlement has not finished (userID "" means every user) and marks each one
// settled once it has. The claim row itself is the durable retry work: it is
// written unsettled, so a crash between the claim and its settlement leaves
// work that the next receipt, confirm or sweep picks up. Settlement is
// idempotent (it acts only on a pending_purchase rebate under a row lock), so
// a retry never pays twice.
func (s *Server) settleUnsettledClaims(userID string) {
	q := "SELECT id, user_id, swap_event_id FROM swap_claims WHERE status = 'verified' AND settled_at IS NULL"
	args := []interface{}{}
	if userID != "" {
		q += " AND user_id = ?"
		args = append(args, userID)
	}
	rows, err := s.db.Query(q+" ORDER BY id LIMIT 500", args...)
	if err != nil {
		log.Printf("[receipt] unsettled claim lookup failed: %v", err)
		return
	}
	type work struct {
		claimID, eventID int
		userID           string
	}
	var todo []work
	for rows.Next() {
		var w work
		if rows.Scan(&w.claimID, &w.userID, &w.eventID) == nil {
			todo = append(todo, w)
		}
	}
	rows.Close()
	for _, w := range todo {
		if !s.verifyFullyFreeRebatesForEvent(w.userID, w.eventID) {
			continue // left unsettled; the next pass tries again
		}
		if _, err := s.db.Exec("UPDATE swap_claims SET settled_at = NOW() WHERE id = ? AND settled_at IS NULL", w.claimID); err != nil {
			log.Printf("[receipt] marking claim %d settled failed: %v", w.claimID, err)
		}
	}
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
