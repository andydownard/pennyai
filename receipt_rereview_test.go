package main

import (
	"encoding/base64"
	"fmt"
	"sync"
	"testing"
	"time"
)

// PR 160 re-review after the main merge (items 1 to 6).

// 1. One photo is one upload however it is encoded.
func TestReceiptImageHash_DecodedBytes(t *testing.T) {
	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 1, 2, 3, 4, 5}
	raw := base64.StdEncoding.EncodeToString(jpeg)
	dataURL := "data:image/jpeg;base64," + raw
	if receiptImageHash([]string{raw}) != receiptImageHash([]string{dataURL}) {
		t.Fatal("raw base64 and a data URL of the same bytes hash differently")
	}
	if receiptImageHash([]string{raw}) != receiptImageHash([]string{raw[:4] + "\n" + raw[4:]}) {
		t.Fatal("line breaks inside base64 change the hash")
	}
	other := base64.StdEncoding.EncodeToString(append(jpeg, 6))
	if receiptImageHash([]string{raw}) == receiptImageHash([]string{other}) {
		t.Fatal("different images hash alike")
	}
	if receiptImageHash([]string{"not base64!"}) == receiptImageHash([]string{"also not base64!"}) {
		t.Fatal("undecodable images collide")
	}
	// Loose base64 that differs only in ignored trailing bits is not one image.
	if receiptImageHash([]string{"QUJDok0"}) == receiptImageHash([]string{"QUJDok1"}) {
		t.Fatal("inputs differing in trailing bits hash alike")
	}
	if receiptImageHash([]string{raw, raw}) == receiptImageHash([]string{raw}) {
		t.Fatal("two photos hash like one")
	}
}

func TestReceiptScan_DataURLReplayOfRawBase64IsDuplicate(t *testing.T) {
	f := newReceiptFixture(t)
	enhanced := stubReceiptScan(f)
	raw := base64.StdEncoding.EncodeToString([]byte("receipt-jpeg-bytes"))
	if out := scanTripReceipt(f, raw, 0); out["_code"] != float64(201) {
		t.Fatalf("first scan = %v", out)
	}
	first := <-enhanced
	out := scanTripReceipt(f, "data:image/jpeg;base64,"+raw, 0)
	if out["action"] != "receipt_duplicate" || out["receipt_id"] != float64(first) {
		t.Fatalf("data URL replay = %v, want the stored receipt %d", out, first)
	}
}

// 2. A housemate's timely upload or receipt protects the acceptance's hold.
func TestHoldProtected_ThroughTheTripAcceptance(t *testing.T) {
	f := newReceiptFixture(t)
	mate := f.withUser(t)
	stranger := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	eventID := f.accept(t, mate.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	tripID, _ := currentTripFor(f.server.db, f.userID)

	protected := func() bool {
		var ok bool
		q := "SELECT " + holdProtectedSQL(fmt.Sprint(eventID), "NOW() + INTERVAL '1 hour'")
		if err := f.server.db.QueryRow(q).Scan(&ok); err != nil {
			t.Fatalf("holdProtectedSQL: %v", err)
		}
		return ok
	}
	if protected() {
		t.Fatal("protected with no upload or claim")
	}
	strangerUpload := stranger.server.beginReceiptUpload(stranger.userID)
	if protected() {
		t.Fatal("a stranger's upload protected the hold")
	}
	f.server.endReceiptUpload(strangerUpload)

	upload := f.server.beginReceiptUpload(f.userID)
	if !protected() {
		t.Fatal("the housemate's pending upload did not protect the hold")
	}
	f.server.endReceiptUpload(upload)

	receiptID := f.tripReceipt(t, tripID, "", todayUTC())
	lineID := f.line(t, receiptID, "OATLY OAT MILK", 400)
	f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id, line_proof)
		SELECT ?, id, deal_id, user_id, 'verified', NOW(), ?, 1 FROM swap_events WHERE id = ?`, receiptID, lineID, eventID)
	if !protected() {
		t.Fatal("the housemate's verified receipt did not protect the hold")
	}
}

// 3. A rejected line never pays, even when rejection races the settlement.
func TestVerify_RejectedLineAfterPriceReadPaysNothing(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	eventID := f.accept(t, f.userID, dealID)
	rebateID := f.pendingRebate(t, f.userID, eventID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "OATLY OAT MILK", 400)
	f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id, line_proof)
		VALUES (?, ?, ?, ?, 'verified', NOW(), ?, 1)`, receiptID, eventID, dealID, f.userID, lineID)
	f.server.db.Exec("UPDATE receipt_line_items SET confidence = 'rejected' WHERE id = ?", lineID)

	if res, err := f.server.verifyFullyFreeRebate(f.userID, rebateID); err != nil || res.outcome != ffNoProof {
		t.Fatalf("verify on a rejected line = %+v, %v; want no proof", res, err)
	}
	if got := f.spent(t, dealID); got != 0 {
		t.Fatalf("spent %d on a rejected line", got)
	}
}

func TestVerify_RejectionAndSettlementNeverBothWin(t *testing.T) {
	for round := 0; round < 6; round++ {
		f := newReceiptFixture(t)
		dealID := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
		eventID := f.accept(t, f.userID, dealID)
		rebateID := f.pendingRebate(t, f.userID, eventID, dealID)
		receiptID := f.receipt(t, "", todayUTC())
		lineID := f.line(t, receiptID, "OATLY OAT MILK", 400)
		f.server.db.Exec("UPDATE receipt_line_items SET matched_name = 'Oat Milk' WHERE id = ?", lineID)
		f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id, line_proof)
			VALUES (?, ?, ?, ?, 'verified', NOW(), ?, 1)`, receiptID, eventID, dealID, f.userID, lineID)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); f.server.verifyFullyFreeRebate(f.userID, rebateID) }()
		go func() { defer wg.Done(); f.confirm(t, receiptID, lineID, false) }()
		wg.Wait()

		status, _ := f.rebate(t, rebateID)
		var conf string
		f.server.db.QueryRow("SELECT confidence FROM receipt_line_items WHERE id = ?", lineID).Scan(&conf)
		if status == "verified" && conf == "rejected" {
			t.Fatalf("round %d: the rebate paid and its line was rejected", round)
		}
		if status != "verified" && f.spent(t, dealID) != 0 {
			t.Fatalf("round %d: brand debited %d without a verified rebate", round, f.spent(t, dealID))
		}
	}
}

// 4. recordVerifiedClaim rechecks membership under lock.
func TestRecordVerifiedClaim_RechecksHouseholdMembership(t *testing.T) {
	for _, who := range []string{"owner", "scanner", "nobody"} {
		t.Run(who+" left", func(t *testing.T) {
			f := newReceiptFixture(t)
			mate := f.withUser(t)
			f.household(t, f.userID, mate.userID)
			dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
			eventID := f.accept(t, mate.userID, dealID)
			tripID, _ := currentTripFor(f.server.db, f.userID)
			receiptID := f.tripReceipt(t, tripID, "", todayUTC())
			lineID := f.line(t, receiptID, "OATLY OAT MILK", 400)
			switch who {
			case "owner":
				f.leave(t, mate.userID)
			case "scanner":
				f.leave(t, f.userID)
			}
			held := time.Now().Add(30 * 24 * time.Hour).UTC().Format("2006-01-02 15:04:05")
			n, err := f.server.recordVerifiedClaim(receiptID, eventID, dealID, mate.userID, held, lineID)
			if err != nil {
				t.Fatalf("recordVerifiedClaim: %v", err)
			}
			want := int64(0)
			if who == "nobody" {
				want = 1
			}
			if n != want {
				t.Fatalf("claims written = %d, want %d", n, want)
			}
		})
	}
}

func TestRecordVerifiedClaim_RejectedOrForeignLineWritesNothing(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	eventID := f.accept(t, f.userID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "OATLY OAT MILK", 400)
	f.server.db.Exec("UPDATE receipt_line_items SET confidence = 'rejected' WHERE id = ?", lineID)
	held := time.Now().Add(30 * 24 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	if n, err := f.server.recordVerifiedClaim(receiptID, eventID, dealID, f.userID, held, lineID); err != nil || n != 0 {
		t.Fatalf("claim on a rejected line = %d, %v; want 0", n, err)
	}
	other := f.receipt(t, "", todayUTC())
	otherLine := f.line(t, other, "OATLY OAT MILK", 400)
	if n, err := f.server.recordVerifiedClaim(receiptID, eventID, dealID, f.userID, held, otherLine); err != nil || n != 0 {
		t.Fatalf("claim on another receipt's line = %d, %v; want 0", n, err)
	}
	stranger := f.withUser(t)
	if n, err := f.server.recordVerifiedClaim(other, eventID, dealID, stranger.userID, held, otherLine); err != nil || n != 0 {
		t.Fatalf("claim for someone else's swap on a legacy receipt = %d, %v; want 0", n, err)
	}
}

// 5. Retry selection and settlement need a line proof.
func TestRetryProvenSettlements_IgnoresLegacyClaims(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "legacy@ml.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	reb10Accept(server, dealID, s)
	ev := mlEventID(t, server, dealID, s.id)
	var receiptID int
	server.db.QueryRow("INSERT INTO receipts (user_id, image_hash) VALUES (?, 'legacy-claim') RETURNING id", s.id).Scan(&receiptID)
	server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id)
		VALUES (?, ?, ?, ?, 'verified', CURRENT_TIMESTAMP, ?)`, receiptID, ev, dealID, s.id, mlLine(t, server, receiptID, 399))
	if n := server.retryProvenSettlements(); n != 0 {
		t.Fatalf("retry tried %d legacy claims, want 0", n)
	}
	server.onSwapPurchaseProven(s.id, ev)
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid'", ev); n != 0 {
		t.Fatalf("a legacy claim paid the rebate (%d rows)", n)
	}
}

// 6. A deal with no grace days gets the ledger's seven days for its trip too.
func TestZeroGraceDaysUseTheSharedSevenDayWindow(t *testing.T) {
	if receiptGraceWindow(0) != 7*24*time.Hour || receiptGraceWindow(-1) != 7*24*time.Hour || receiptGraceWindow(3) != 3*24*time.Hour {
		t.Fatal("receiptGraceWindow does not fall back to seven days")
	}
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	f.server.db.Exec("UPDATE brand_deals SET receipt_grace_days = 0 WHERE id = ?", dealID)
	eventID := f.accept(t, f.userID, dealID)
	f.server.db.Exec("UPDATE swap_events SET created_at = NOW() - INTERVAL '3 days' WHERE id = ?", eventID)
	tripID, err := currentTripFor(f.server.db, f.userID)
	if err != nil {
		t.Fatal(err)
	}
	var days int
	if err := f.server.db.QueryRow(`SELECT EXTRACT(DAY FROM deadline - accepted_at)::int FROM trip_swaps WHERE trip_id = ? AND swap_event_id = ?`,
		tripID, eventID).Scan(&days); err != nil {
		t.Fatalf("a three-day-old acceptance with zero grace days was not snapshotted: %v", err)
	}
	if days != 7 {
		t.Fatalf("deadline is %d days after accept, want 7", days)
	}
}
