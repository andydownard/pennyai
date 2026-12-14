package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// brandDigestData holds the metrics for a brand's weekly email digest.
// Shopper counts are nil when withheld under the five-shopper floor
// (shownCount); the email says "Fewer than 5".
type brandDigestData struct {
	CompanyName        string
	WeekLabel          string
	TotalOffered       *int
	TotalAccepted      *int
	TotalDeclined      *int
	AcceptRate         *int
	SpentCentsThisWeek int
	VerifiedPurchases  *int
	PendingClaims      *int
	BalanceCents       int
	ActiveDeals        int
	DashboardURL       string
	UnsubscribeURL     string
}

// countText writes a shopper count for the recap, or "Fewer than 5" when it
// is withheld.
func countText(n *int) string {
	if n == nil {
		return "Fewer than 5"
	}
	return strconv.Itoa(*n)
}

// rateText writes a percent for the recap, or "Fewer than 5 shoppers" when
// it is withheld.
func rateText(n *int) string {
	if n == nil {
		return "Fewer than 5 shoppers"
	}
	return strconv.Itoa(*n) + "%"
}

// runBrandDigestLoop starts a background goroutine that checks hourly
// whether any brand users are due for a weekly email digest.
// Sends at most one digest per brand per 7 days. Idempotent and safe.
func (s *Server) runBrandDigestLoop() {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()
	tickLoop("sendPendingBrandDigests", ticker.C, s.sendPendingBrandDigests)
}

// sendPendingBrandDigests finds all brand users who haven't received
// a digest in 7+ days and sends them one.
func (s *Server) sendPendingBrandDigests() {
	if s.config.SendGridAPIKey == "" {
		return // no email capability
	}

	cutoff := time.Now().Add(-7 * 24 * time.Hour).Format("2006-01-02 15:04:05")
	rows, err := s.db.Query(`
		SELECT id, email, company_name FROM brand_users
		WHERE digest_opt_out = 0 AND verified = 1
		AND (last_digest_at IS NULL OR last_digest_at < ?)
		AND EXISTS (SELECT 1 FROM brand_deals bd WHERE bd.brand_user_id = brand_users.id AND bd.review_status = 'approved')
	`, cutoff)
	if err != nil {
		log.Printf("[brand-digest] query error: %v", err)
		return
	}
	defer rows.Close()

	type brandUser struct {
		id          string
		email       string
		companyName string
	}
	var users []brandUser
	for rows.Next() {
		var u brandUser
		rows.Scan(&u.id, &u.email, &u.companyName)
		users = append(users, u)
	}

	for _, u := range users {
		if err := s.sendBrandDigest(u.id, u.email, u.companyName); err != nil {
			log.Printf("[brand-digest] failed for brand_user %s: %v", u.id, err)
		} else {
			log.Printf("[brand-digest] sent to brand_user %s", u.id) // the id, never the email
		}
	}
}

// brandDigestFor gathers one brand's recap for the week before now. Every
// shopper count shows only with five different shoppers behind it
// (shownCount), and the accept rate only when both its counts show.
func (s *Server) brandDigestFor(brandUserID, companyName string, now time.Time) brandDigestData {
	weekStart := now.Add(-7 * 24 * time.Hour).Format("2006-01-02")
	weekEnd := now.Format("2006-01-02")
	weekLabel := fmt.Sprintf("%s – %s",
		now.Add(-7*24*time.Hour).Format("Jan 2"),
		now.Format("Jan 2, 2006"))

	var offered, accepted, declined, offeredBy, acceptedBy, declinedBy int
	s.db.QueryRow(`
		SELECT COUNT(CASE WHEN se.action = 'offered' THEN 1 END),
		       COUNT(CASE WHEN se.action = 'accepted' THEN 1 END),
		       COUNT(CASE WHEN se.action = 'declined' THEN 1 END),
		       COUNT(DISTINCT CASE WHEN se.action = 'offered' THEN se.user_id END),
		       COUNT(DISTINCT CASE WHEN se.action = 'accepted' THEN se.user_id END),
		       COUNT(DISTINCT CASE WHEN se.action = 'declined' THEN se.user_id END)
		FROM swap_events se
		JOIN brand_deals bd ON bd.id = se.deal_id
		WHERE bd.brand_user_id = ? AND se.created_at >= ? AND se.created_at < ?
	`, brandUserID, weekStart, weekEnd).Scan(&offered, &accepted, &declined, &offeredBy, &acceptedBy, &declinedBy)
	totalOffered, totalAccepted := shownCount(offered, offeredBy), shownCount(accepted, acceptedBy)

	var verified, verifiedBy, pending, pendingBy int
	s.db.QueryRow(`
		SELECT COUNT(*), COUNT(DISTINCT sc.user_id) FROM swap_claims sc
		JOIN brand_deals bd ON bd.id = sc.deal_id
		WHERE bd.brand_user_id = ? AND sc.status = 'verified' AND sc.created_at >= ? AND sc.created_at < ?
	`, brandUserID, weekStart, weekEnd).Scan(&verified, &verifiedBy)
	s.db.QueryRow(`
		SELECT COUNT(*), COUNT(DISTINCT sc.user_id) FROM swap_claims sc
		JOIN brand_deals bd ON bd.id = sc.deal_id
		WHERE bd.brand_user_id = ? AND sc.status = 'pending'
	`, brandUserID).Scan(&pending, &pendingBy)

	var balanceCents int
	s.db.QueryRow(`SELECT COALESCE(balance_cents, 0) FROM brand_balance WHERE brand_user_id = ?`,
		brandUserID).Scan(&balanceCents)

	var activeDeals int
	s.db.QueryRow(`SELECT COUNT(*) FROM brand_deals WHERE brand_user_id = ? AND status = 'active'`,
		brandUserID).Scan(&activeDeals)

	return brandDigestData{
		CompanyName:        companyName,
		WeekLabel:          weekLabel,
		TotalOffered:       totalOffered,
		TotalAccepted:      totalAccepted,
		TotalDeclined:      shownCount(declined, declinedBy),
		AcceptRate:         shownPercent(totalAccepted, totalOffered),
		SpentCentsThisWeek: s.brandLedgerSpendCents(brandUserID, weekStart, weekEnd),
		VerifiedPurchases:  shownCount(verified, verifiedBy),
		PendingClaims:      shownCount(pending, pendingBy),
		BalanceCents:       balanceCents,
		ActiveDeals:        activeDeals,
		DashboardURL:       s.brandPortalURL(),
	}
}

// sendBrandDigest composes and sends a weekly email digest for one brand user.
func (s *Server) sendBrandDigest(brandUserID string, email, companyName string) error {
	data := s.brandDigestFor(brandUserID, companyName, time.Now())

	subject := fmt.Sprintf("Your Groflo Weekly Recap — %s", data.WeekLabel)

	// SAFETY: Update dedup flag BEFORE sending email. Missing one weekly digest
	// is recoverable; duplicate email is trust-eroding (per CLAUDE.md hard rule).
	// The approved-deal test sits in the same statement as the claim, so
	// eligibility and the once-a-week guard are one atomic step.
	// Only a verified address that has not opted out is mailed.
	res, err := s.db.Exec(`UPDATE brand_users SET last_digest_at = datetime('now') WHERE id = ? AND verified = 1 AND digest_opt_out = 0
		AND COALESCE(verify_token, '') <> '' AND (last_digest_at IS NULL OR last_digest_at < ?)
		AND EXISTS (SELECT 1 FROM brand_deals bd WHERE bd.brand_user_id = brand_users.id AND bd.review_status = 'approved')`,
		brandUserID, time.Now().Add(-7*24*time.Hour).Format("2006-01-02 15:04:05"))
	if err != nil {
		return fmt.Errorf("update last_digest_at: %w", err)
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return nil // Already sent by another process
	}

	// The unsubscribe link is signed with this account's own verify token,
	// which the claim above proved is set.
	var verifyToken string
	if err := s.db.QueryRow("SELECT COALESCE(verify_token, '') FROM brand_users WHERE id = ?", brandUserID).Scan(&verifyToken); err != nil || verifyToken == "" {
		return fmt.Errorf("read verify_token: %v", err)
	}
	data.UnsubscribeURL = brandUnsubscribeURL(s.config.AppBaseURL, brandUserID, verifyToken)
	body := buildBrandDigestHTML(data)
	headers := map[string]string{
		"List-Unsubscribe":      "<" + data.UnsubscribeURL + ">",
		"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
	}
	if err := s.sendTransactionalEmailWithHeaders(email, subject, "", body, headers); err != nil {
		log.Printf("[brand-digest] email failed for brand_user %s (dedup flag set, will retry next week): %v", brandUserID, err)
		return err
	}

	return nil
}

// buildBrandDigestHTML generates the HTML email body for the weekly brand digest.
func buildBrandDigestHTML(d brandDigestData) string {
	spent := signedDollars(d.SpentCentsThisWeek)
	balance := signedDollars(d.BalanceCents)

	return fmt.Sprintf(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"></head>
<body style="margin:0;padding:0;background:#f5f5f5;font-family:'Avenir','Avenir Next',-apple-system,BlinkMacSystemFont,'Segoe UI',sans-serif;">
<table width="100%%" cellpadding="0" cellspacing="0" style="max-width:560px;margin:0 auto;background:#fff;border-radius:12px;overflow:hidden;margin-top:24px;margin-bottom:24px;">
<tr><td style="background:#35644F;padding:24px 28px;text-align:center;">
  <div style="color:#fff;font-size:24px;font-weight:700;">Groflo</div>
  <div style="color:rgba(255,255,255,0.85);font-size:13px;margin-top:4px;">Weekly Brand Recap</div>
</td></tr>
<tr><td style="padding:28px;">
  <div style="font-size:16px;color:#333;margin-bottom:16px;">Hi %s,</div>
  <div style="font-size:14px;color:#666;margin-bottom:20px;">Here's how your campaigns performed this week (%s):</div>

  <!-- Metrics grid -->
  <table width="100%%" cellpadding="0" cellspacing="0" style="margin-bottom:20px;">
  <tr>
    <td width="50%%" style="padding:12px;background:#f9f9f9;border-radius:8px;">
      <div style="font-size:28px;font-weight:700;color:#35644F;">%s</div>
      <div style="font-size:12px;color:#888;">Swaps Offered</div>
    </td>
    <td width="8"></td>
    <td width="50%%" style="padding:12px;background:#f9f9f9;border-radius:8px;">
      <div style="font-size:28px;font-weight:700;color:#35644F;">%s</div>
      <div style="font-size:12px;color:#888;">Accepted</div>
    </td>
  </tr>
  <tr><td colspan="3" height="8"></td></tr>
  <tr>
    <td width="50%%" style="padding:12px;background:#f9f9f9;border-radius:8px;">
      <div style="font-size:28px;font-weight:700;color:#35644F;">%s</div>
      <div style="font-size:12px;color:#888;">Accept Rate</div>
    </td>
    <td width="8"></td>
    <td width="50%%" style="padding:12px;background:#f9f9f9;border-radius:8px;">
      <div style="font-size:28px;font-weight:700;color:#35644F;">%s</div>
      <div style="font-size:12px;color:#888;">Verified Purchases</div>
    </td>
  </tr>
  </table>

  <!-- Summary -->
  <table width="100%%" cellpadding="0" cellspacing="0" style="margin-bottom:24px;border:1px solid #eee;border-radius:8px;">
  <tr>
    <td style="padding:12px 16px;border-bottom:1px solid #eee;">
      <span style="font-size:13px;color:#888;">Spent this week</span>
      <span style="float:right;font-size:14px;font-weight:600;color:#333;">%s</span>
    </td>
  </tr>
  <tr>
    <td style="padding:12px 16px;border-bottom:1px solid #eee;">
      <span style="font-size:13px;color:#888;">Account balance</span>
      <span style="float:right;font-size:14px;font-weight:600;color:#333;">%s</span>
    </td>
  </tr>
  <tr>
    <td style="padding:12px 16px;border-bottom:1px solid #eee;">
      <span style="font-size:13px;color:#888;">Active deals</span>
      <span style="float:right;font-size:14px;font-weight:600;color:#333;">%d</span>
    </td>
  </tr>
  <tr>
    <td style="padding:12px 16px;">
      <span style="font-size:13px;color:#888;">Pending claims</span>
      <span style="float:right;font-size:14px;font-weight:600;color:#333;">%s</span>
    </td>
  </tr>
  </table>

  <!-- CTA -->
  <div style="text-align:center;margin-bottom:24px;">
    <a href="%s" style="display:inline-block;background:#35644F;color:#fff;text-decoration:none;padding:14px 32px;border-radius:8px;font-size:15px;font-weight:600;">View Dashboard</a>
  </div>

  <div style="font-size:12px;color:#bbb;text-align:center;line-height:1.5;">
    You're receiving this because you have an active brand account on Groflo.<br>
    <a href="%s" style="color:#888;">Unsubscribe</a> from weekly recaps.
  </div>
</td></tr>
</table>
</body></html>`,
		escapeHTML(d.CompanyName), d.WeekLabel,
		countText(d.TotalOffered), countText(d.TotalAccepted),
		rateText(d.AcceptRate), countText(d.VerifiedPurchases),
		spent, balance,
		d.ActiveDeals, countText(d.PendingClaims),
		d.DashboardURL, escapeHTML(d.UnsubscribeURL),
	)
}

// escapeHTML escapes a string for safe inclusion in HTML.
func escapeHTML(s string) string {
	return html.EscapeString(s)
}

// brandUnsubscribeMax caps signed unsubscribe requests per IP per hour.
const brandUnsubscribeMax = 30

// brandUnsubscribeSig signs a brand id for the recap's unsubscribe link. The
// key is the account's own verify token, a random secret that only the
// server and that mailbox have ever seen, so no new secret is needed.
func brandUnsubscribeSig(brandUserID, verifyToken string) string {
	mac := hmac.New(sha256.New, []byte(verifyToken))
	mac.Write([]byte("brand-recap-unsubscribe:" + brandUserID))
	return hex.EncodeToString(mac.Sum(nil))
}

// brandUnsubscribeURL is the signed one-click unsubscribe link for a recap.
func brandUnsubscribeURL(baseURL, brandUserID, verifyToken string) string {
	q := url.Values{"b": {brandUserID}, "s": {brandUnsubscribeSig(brandUserID, verifyToken)}}
	return baseURL + "/brand/unsubscribe?" + q.Encode()
}

// signedUnsubscribeBrand returns the brand id a signed unsubscribe link names,
// or "" when the signature does not match that account.
func (s *Server) signedUnsubscribeBrand(r *http.Request) string {
	id, sig := r.URL.Query().Get("b"), r.URL.Query().Get("s")
	if id == "" || sig == "" {
		return ""
	}
	var verifyToken string
	if err := s.db.QueryRow("SELECT COALESCE(verify_token, '') FROM brand_users WHERE id = ?", id).Scan(&verifyToken); err != nil || verifyToken == "" {
		return ""
	}
	if !hmac.Equal([]byte(sig), []byte(brandUnsubscribeSig(id, verifyToken))) {
		return ""
	}
	return id
}

// handleBrandUnsubscribe handles GET/POST /brand/unsubscribe, the opt-out from
// weekly recaps. The recap's signed link (?b=&s=) needs no login; without one
// a brand session is used. GET only shows the button, so a mail scanner that
// opens the link changes nothing; POST (the button, or a mail client's
// List-Unsubscribe-Post one-click) opts out, and repeating it is harmless.
func (s *Server) handleBrandUnsubscribe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var brandUserID string
	if r.URL.Query().Has("b") || r.URL.Query().Has("s") {
		// Public link: throttle per IP before any lookup.
		if checkRateLimitBucket(&s.parseLimiter, "brand-unsubscribe:"+getClientIP(r), time.Hour, brandUnsubscribeMax) {
			writeBrandPage(w, http.StatusTooManyRequests, "Too many tries", "Wait a while, then use the link again.")
			return
		}
		if brandUserID = s.signedUnsubscribeBrand(r); brandUserID == "" {
			writeBrandPage(w, http.StatusBadRequest, "This link does not work", "Use the Unsubscribe link in your newest weekly recap email.")
			return
		}
	} else if cookie, err := r.Cookie("brand_session"); err == nil {
		if bs, ok := s.getBrandSession(cookie.Value); ok {
			brandUserID = bs.BrandUserID
		}
	}

	if brandUserID == "" {
		writeBrandPage(w, http.StatusOK, "Unsubscribe from Groflo Weekly Recaps", "Use the Unsubscribe link at the bottom of your weekly recap email, or sign in to the brand portal.")
		return
	}

	if r.Method == http.MethodPost {
		if _, err := s.db.Exec("UPDATE brand_users SET digest_opt_out = 1 WHERE id = ?", brandUserID); err != nil {
			log.Printf("[brand-digest] unsubscribe failed for brand_user %s: %v", brandUserID, err)
			writeBrandPage(w, http.StatusInternalServerError, "Something went wrong", "Try the link again in a minute.")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><body style="font-family:sans-serif;text-align:center;padding:60px 20px;">
		<h2 style="color:#35644F;">Unsubscribed</h2>
		<p>You won't receive weekly recap emails anymore.</p>
		<p><a href="/brand/dashboard">Back to Dashboard</a></p>
		</body></html>`))
		return
	}

	w.Header().Set("Content-Type", "text/html")
	w.Write([]byte(`<html><body style="font-family:sans-serif;text-align:center;padding:60px 20px;">
	<h2>Unsubscribe from Weekly Recaps?</h2>
	<p>You'll stop receiving weekly performance summaries.</p>
	<form method="POST"><button type="submit" style="background:#35644F;color:#fff;border:none;padding:12px 32px;border-radius:8px;font-size:15px;cursor:pointer;">Unsubscribe</button></form>
	</body></html>`))
}

// signedDollars formats cents as dollars with a leading minus for a negative
// amount: -150 is "-$1.50", never "$-1.-50".
func signedDollars(cents int) string {
	sign := ""
	if cents < 0 {
		sign = "-"
		cents = -cents
	}
	return fmt.Sprintf("%s$%d.%02d", sign, cents/100, cents%100)
}

// brandLedgerSpendCents is what the ledger charged the brand in [start, end):
// swap fees plus rebates paid. Holds are not spent; released holds came back.
func (s *Server) brandLedgerSpendCents(brandUserID, start, end string) int {
	var cents int
	s.db.QueryRow(`SELECT COALESCE(SUM(amount_cents), 0) FROM brand_transactions
		WHERE brand_user_id = ? AND type IN ('swap_fee', 'rebate_paid') AND created_at >= ? AND created_at < ?`,
		brandUserID, start, end).Scan(&cents)
	return cents
}
