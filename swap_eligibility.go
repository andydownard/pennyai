package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// One server rule decides whether a shopper may see a sponsored swap. Penny
// applies it when she picks a swap (checkDealsForItems), when the list
// reloads its pending swaps (handleListSwaps), and when the shopper accepts
// (handleSwapAction). Every read error withholds the swap.

// swapViewer is what the rule needs to know about the shopper. ok is false
// when any of it could not be read; such a viewer sees no swaps.
type swapViewer struct {
	ok        bool
	optedIn   bool // "Show sponsored deals" (users.penny_deals)
	allergens []string
}

// swapDealGate is what the rule needs to know about one deal.
type swapDealGate struct {
	id                      int
	brandUserID             int // the brand account paying for the swap; 0 for a house deal
	dealType                string
	allergenNotes           string
	offerProduct            string
	offerBrand              string
	trialProductName        string // the product a trial deal adds to the list
	requireVerifiedIdentity int
}

// loadSwapViewer reads the shopper's sponsored-deals setting and the
// household's allergens.
func loadSwapViewer(q dbExecer, userID string) swapViewer {
	var deals int
	if err := q.QueryRow("SELECT COALESCE(penny_deals, 0) FROM users WHERE id = ?", userID).Scan(&deals); err != nil {
		return swapViewer{}
	}
	allergens, err := householdAllergens(q, userID)
	if err != nil {
		return swapViewer{}
	}
	return swapViewer{ok: true, optedIn: deals == 1, allergens: allergens}
}

// swapEligible is the one eligibility rule. At accept time q is the accept
// transaction: it holds the household advisory lock for a fully_free deal, and
// the shopper's users row for the sponsored swap cap.
func swapEligible(q dbExecer, userID string, v swapViewer, d swapDealGate) bool {
	if !v.ok || !v.optedIn {
		return false
	}
	// The text checked covers every product the swap puts on the list.
	if dealBlockedByAllergens(v.allergens, d.allergenNotes, d.offerProduct+" "+d.trialProductName, d.offerBrand) {
		return false
	}
	if d.dealType == "fully_free" && fullyFreeBlocked(q, userID, d.id, d.requireVerifiedIdentity) {
		return false
	}
	if d.brandUserID > 0 && sponsoredSwapLimited(q, userID, d.brandUserID) {
		return false
	}
	return true
}

// Sponsored swaps (a deal with a brand account, which pays swapAcceptFeeCents
// at every accept) have two more gates against fee farming (owner decision,
// Andy 2026-12-14). Both are part of swapEligible, so a swap the shopper could
// not accept is never offered either.
const (
	// sponsoredAcceptsPerBrandPerWeek is the most sponsored swaps of one brand
	// account a shopper may accept in any sponsoredAcceptWindow.
	sponsoredAcceptsPerBrandPerWeek = 3
	sponsoredAcceptWindow           = 7 * 24 * time.Hour
	// sponsoredSwapMinAccountAge: a younger account sees no sponsored swap.
	sponsoredSwapMinAccountAge = 24 * time.Hour
)

// accountYoungerSQL is true for the users row aliased u when it was created
// less than its argument (seconds) ago, on the database clock. The fully_free
// cooling period and the sponsored swap age use it.
const accountYoungerSQL = "u.created_at > NOW() - make_interval(secs => ?)"

// sponsoredSwapLimited reports whether userID may take no further sponsored
// swap of brandUserID: the account is younger than sponsoredSwapMinAccountAge,
// or it accepted sponsoredAcceptsPerBrandPerWeek of that brand account's swaps
// (whatever brand name each deal shows) within sponsoredAcceptWindow. A read
// error counts as limited.
//
// At accept, q is the accept transaction, which has locked the shopper's users
// row (lockHouseholdUsers) before this runs. A second accept by the same
// shopper waits on that lock until the first commits, and this count, a new
// READ COMMITTED statement, then sees the first accept. So concurrent accepts
// never pass the cap, without a separate check-then-act.
func sponsoredSwapLimited(q dbExecer, userID string, brandUserID int) bool {
	var limited bool
	err := q.QueryRow(`SELECT `+accountYoungerSQL+` OR (SELECT COUNT(*) FROM swap_events se
			JOIN brand_deals bd ON bd.id = se.deal_id
			WHERE se.user_id = u.id AND se.action = 'accepted' AND bd.brand_user_id = ?
			  AND se.created_at > NOW() - make_interval(secs => ?)) >= ?
		FROM users u WHERE u.id = ?`,
		sponsoredSwapMinAccountAge.Seconds(), brandUserID, sponsoredAcceptWindow.Seconds(),
		sponsoredAcceptsPerBrandPerWeek, userID).Scan(&limited)
	return err != nil || limited
}

// dealMatchesItem is the offer-time match: the deal's competitor product
// appears in the item's brand and name. Restore and accept reuse it so a
// swap is never shown or paid on an item that has since changed.
func dealMatchesItem(competitorProduct, itemBrand, itemName string) bool {
	competitor := strings.ToLower(strings.TrimSpace(competitorProduct))
	if competitor == "" {
		return false
	}
	return strings.Contains(strings.ToLower(itemBrand+" "+itemName), competitor) ||
		strings.Contains(strings.ToLower(itemName), competitor)
}

// liveHouseholdItemsSQL is a WHERE fragment for col (a list_items.user_id
// column) that matches items owned by userID or by a current member of
// userID's household. Membership is resolved inside the same statement as
// the items it filters, never from a list read earlier, so someone who has
// left the household drops out at once.
func liveHouseholdItemsSQL(col, userID string) (string, []interface{}) {
	return "(" + col + " = ? OR " + col + ` IN (SELECT hm.user_id FROM household_members hm
		WHERE hm.household_id = (SELECT household_id FROM users WHERE id = ? AND household_id IS NOT NULL)))`,
		[]interface{}{userID, userID}
}

// The Penny slider runs from Convenience (0) to Savings (100), as its labels
// say. Both the deal filter and Penny's context read it through these.
const (
	sliderConvenienceMax = 33
	sliderSavingsMin     = 67
)

func sliderPrefersConvenience(slider int) bool { return slider <= sliderConvenienceMax }
func sliderPrefersSavings(slider int) bool     { return slider >= sliderSavingsMin }

// lockUsersInOrder locks the users rows of ids FOR UPDATE in id order, the
// one order every multi-user lock in the app uses (join, referral credit,
// accept), so two transactions never wait on each other in a cycle.
func lockUsersInOrder(tx dbExecer, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := tx.Query("SELECT id FROM users WHERE id IN ("+ph+") ORDER BY id FOR UPDATE", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}

// lockHouseholdUsers locks, in id order, the users rows of userID and of
// everyone in userID's household. Accept and check-off call it before they
// read any item, so all locks in a household are taken in one order. The lock
// is FOR NO KEY UPDATE: it still makes a join or leave (FOR UPDATE) and
// another accept or check-off wait, but not a foreign-key check (KEY SHARE)
// from an insert that references the user, which would otherwise wait in a
// cycle with the item lock.
func lockHouseholdUsers(tx dbExecer, userID string) error {
	rows, err := tx.Query(`SELECT id FROM users
		WHERE id = ? OR (household_id IS NOT NULL AND household_id = (SELECT household_id FROM users WHERE id = ?))
		ORDER BY id FOR NO KEY UPDATE`, userID, userID)
	if err != nil {
		return err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		found = found || id == userID
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !found {
		return sql.ErrNoRows
	}
	return nil
}

// offerItemKey is the revision of a list item an offer is bound to: its name
// and brand as they were when Penny offered the swap. Restore and accept
// refuse an offer whose item no longer has the same key, so an edit such as
// "milk" to "oat milk" is never overwritten by an old swap.
func offerItemKey(name, brand string) string {
	return strings.ToLower(strings.TrimSpace(name)) + "\x1f" + strings.ToLower(strings.TrimSpace(brand))
}

// householdItemSQL reads a list item's name and brand when the item is on
// the caller's household list; its arguments are the caller's user id and the
// item id. Membership is resolved in this statement, never from a list read
// earlier. Accept adds its own conditions and row locks; decline reads it as
// it is.
const householdItemSQL = `SELECT li.name, COALESCE(li.brand, '')
	FROM list_items li
	JOIN users owner ON owner.id = li.user_id
	JOIN users me ON me.id = ?
	WHERE li.id = ?
	  AND (li.user_id = me.id OR (me.household_id IS NOT NULL AND owner.household_id = me.household_id))`

// hasLiveOffer reports whether Penny offered dealID on itemID to userID at the
// item's current revision (itemKey, offerItemKey) and the user has not
// declined that offer since (REB-1). Accept and decline both require it, so a
// shopper can act only on a swap they were shown.
func hasLiveOffer(q dbExecer, userID string, dealID, itemID int, itemKey string) (bool, error) {
	var one int
	err := q.QueryRow(`SELECT 1 FROM swap_events se
		WHERE se.user_id = ? AND se.deal_id = ? AND se.item_id = ? AND se.action = 'offered'
		  AND se.item_key = ?
		  AND NOT EXISTS (
		    SELECT 1 FROM swap_events se2
		    WHERE se2.user_id = se.user_id AND se2.deal_id = se.deal_id AND se2.item_id = se.item_id
		      AND se2.action = 'declined' AND se2.id > se.id
		  )
		LIMIT 1`, userID, dealID, itemID, itemKey).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// sponsoredDealsBackfill names the one-time data migration that turned "Show
// sponsored deals" on for every user who existed before the default changed.
const sponsoredDealsBackfill = "penny_deals_default_on_2026_12_13"

// sponsoredDealsDefaultOn makes "Show sponsored deals" on by default (owner
// decision 2026-12-13). New users get it where they are created
// (upsertClerkUser, createPhonelessTestUser); the column itself is never
// altered. Existing users are turned on once: the data_migrations row is
// claimed in the same transaction as the update, so a later boot, or a
// concurrent one, never flips back on a user who has since turned it off.
func sponsoredDealsDefaultOn(db *sql.DB) error {
	return runDataMigrationOnce(db, sponsoredDealsBackfill, "UPDATE users SET penny_deals = 1 WHERE penny_deals <> 1")
}

// shareInvitesExpiry names the one-time data migration that expired every
// unused invite a list share link ever carried. Those codes were shown to
// whoever opened the link; the join claim also refuses them.
const shareInvitesExpiry = "expire_share_link_invites_2026_12_13"

func expireShareLinkInvites(db *sql.DB) error {
	return runDataMigrationOnce(db, shareInvitesExpiry, `UPDATE invites SET expires_at = NOW()
		WHERE used_by IS NULL AND expires_at > NOW()
		  AND code IN (SELECT invite_code FROM shared_links WHERE COALESCE(invite_code, '') <> '')`)
}

// runDataMigrationOnce runs stmt the first time name is seen, ever. The
// data_migrations row is claimed in the same transaction as stmt, so a later
// or concurrent boot never runs it again.
func runDataMigrationOnce(db *sql.DB, name, stmt string) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS data_migrations (
		name       TEXT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("INSERT INTO data_migrations (name) VALUES ($1) ON CONFLICT DO NOTHING", name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil // already applied
	}
	if _, err := tx.Exec(stmt); err != nil {
		return err
	}
	return tx.Commit()
}

// householdAllergens returns the union of allergens declared by userID and
// every member of userID's household, lowercased. It reports read and parse
// errors, so a safety check can fail closed.
func householdAllergens(q dbExecer, userID string) ([]string, error) {
	var hhID int64
	if err := q.QueryRow("SELECT COALESCE(household_id, 0) FROM users WHERE id = ?", userID).Scan(&hhID); err != nil {
		return nil, err
	}
	rows, err := q.Query(`SELECT COALESCE(allergens::text, '[]') FROM user_dietary_profiles
		WHERE user_id = ? OR (? <> 0 AND user_id IN (SELECT user_id FROM household_members WHERE household_id = ?))`,
		userID, hhID, hhID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	set := map[string]bool{}
	out := []string{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var list []string
		if err := json.Unmarshal([]byte(raw), &list); err != nil {
			return nil, err
		}
		for _, a := range list {
			a = strings.ToLower(strings.TrimSpace(a))
			if a != "" && !set[a] {
				set[a] = true
				out = append(out, a)
			}
		}
	}
	if err := rows.Err(); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	return out, nil
}
