package main

import (
	"database/sql"
	"encoding/json"
	"strings"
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
	dealType                string
	allergenNotes           string
	offerProduct            string
	offerBrand              string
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

// swapEligible is the one eligibility rule. For a fully_free deal at accept
// time, q is the transaction holding the household advisory lock.
func swapEligible(q dbExecer, userID string, v swapViewer, d swapDealGate) bool {
	if !v.ok || !v.optedIn {
		return false
	}
	if dealBlockedByAllergens(v.allergens, d.allergenNotes, d.offerProduct, d.offerBrand) {
		return false
	}
	if d.dealType == "fully_free" && fullyFreeBlocked(q, userID, d.id, d.requireVerifiedIdentity) {
		return false
	}
	return true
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

// sponsoredDealsBackfill names the one-time data migration that turned "Show
// sponsored deals" on for every user who existed before the default changed.
const sponsoredDealsBackfill = "penny_deals_default_on_2026_12_13"

// sponsoredDealsDefaultOn makes "Show sponsored deals" on by default (owner
// decision 2026-12-13). New users get it from the column default. Existing
// users are turned on once: the data_migrations row is claimed in the same
// transaction as the update, so a later boot, or a concurrent one, never
// flips back on a user who has since turned it off.
func sponsoredDealsDefaultOn(db *sql.DB) error {
	if _, err := db.Exec("ALTER TABLE users ALTER COLUMN penny_deals SET DEFAULT 1"); err != nil {
		return err
	}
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
	res, err := tx.Exec("INSERT INTO data_migrations (name) VALUES ('" + sponsoredDealsBackfill + "') ON CONFLICT DO NOTHING")
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil // already applied
	}
	if _, err := tx.Exec("UPDATE users SET penny_deals = 1 WHERE penny_deals <> 1"); err != nil {
		return err
	}
	return tx.Commit()
}

// householdAllergens returns the union of allergens declared by userID and
// every member of userID's household, lowercased. Unlike
// getHouseholdAllergens it reports read and parse errors, so a safety check
// can fail closed.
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
